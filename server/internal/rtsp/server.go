package rtsp

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ifeelsam/sightline/server/internal/h26x"
	"github.com/ifeelsam/sightline/server/internal/hub"
	"github.com/ifeelsam/sightline/server/internal/wire"
)

// Server is a read-only RTSP server: rtsp://host:8554/cam/<id> (and
// /sightline for the default camera). Media goes over the RTSP TCP
// connection (interleaved), which every common client supports and which
// never loses packets.
type Server struct {
	Hub *hub.Hub
	Log *slog.Logger
}

func (s *Server) Serve(ln net.Listener) error {
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go s.handle(c)
	}
}

type rtspReq struct {
	method, uri string
	hdr         map[string]string
}

func readReq(br *bufio.Reader) (*rtspReq, error) {
	for {
		// Skip interleaved packets the client sends (RTCP receiver reports).
		b, err := br.Peek(1)
		if err != nil {
			return nil, err
		}
		if b[0] != '$' {
			break
		}
		var h [4]byte
		if _, err := io.ReadFull(br, h[:]); err != nil {
			return nil, err
		}
		if _, err := br.Discard(int(binary.BigEndian.Uint16(h[2:]))); err != nil {
			return nil, err
		}
	}
	line, err := br.ReadString('\n')
	if err != nil {
		return nil, err
	}
	f := strings.Fields(line)
	if len(f) < 3 {
		return nil, fmt.Errorf("bad request line %q", strings.TrimSpace(line))
	}
	req := &rtspReq{method: f[0], uri: f[1], hdr: map[string]string{}}
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		l = strings.TrimSpace(l)
		if l == "" {
			break
		}
		k, v, _ := strings.Cut(l, ":")
		req.hdr[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	if n, _ := strconv.Atoi(req.hdr["content-length"]); n > 0 && n < 1<<16 {
		br.Discard(n)
	}
	return req, nil
}

type rtspConn struct {
	s       *Server
	c       net.Conn
	br      *bufio.Reader
	wmu     sync.Mutex
	bw      *bufio.Writer
	cam     *hub.Camera
	session string
	chans   map[int]byte // track (0 video, 1 audio) -> RTP channel
	playing chan struct{}
}

func (s *Server) handle(c net.Conn) {
	defer c.Close()
	rc := &rtspConn{s: s, c: c, br: bufio.NewReader(c), bw: bufio.NewWriterSize(c, 256<<10), chans: map[int]byte{},
		session: fmt.Sprintf("%08x", randUint32())}
	stop := make(chan struct{})
	defer close(stop)
	for {
		c.SetReadDeadline(time.Now().Add(90 * time.Second))
		req, err := readReq(rc.br)
		if err != nil {
			return
		}
		if !rc.serve(req, stop) {
			return
		}
	}
}

func (rc *rtspConn) reply(req *rtspReq, status string, hdr map[string]string, body string) {
	var b strings.Builder
	fmt.Fprintf(&b, "RTSP/1.0 %s\r\nCSeq: %s\r\nServer: sightline\r\n", status, req.hdr["cseq"])
	for k, v := range hdr {
		fmt.Fprintf(&b, "%s: %s\r\n", k, v)
	}
	if body != "" {
		fmt.Fprintf(&b, "Content-Length: %d\r\n", len(body))
	}
	b.WriteString("\r\n" + body)
	rc.wmu.Lock()
	rc.c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	rc.bw.WriteString(b.String())
	rc.bw.Flush()
	rc.wmu.Unlock()
}

func camFromURI(h *hub.Hub, uri string) *hub.Camera {
	p := uri
	if i := strings.Index(p, "://"); i >= 0 {
		p = p[i+3:]
		if j := strings.IndexByte(p, '/'); j >= 0 {
			p = p[j:]
		} else {
			p = "/"
		}
	}
	p, _, _ = strings.Cut(p, "?")
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case len(parts) >= 2 && parts[0] == "cam":
		return h.Get(parts[1])
	case len(parts) >= 1 && (parts[0] == "sightline" || parts[0] == ""):
		return h.Get("default")
	}
	return nil
}

func (rc *rtspConn) serve(req *rtspReq, stop chan struct{}) bool {
	switch req.method {
	case "OPTIONS":
		rc.reply(req, "200 OK", map[string]string{"Public": "OPTIONS, DESCRIBE, SETUP, PLAY, TEARDOWN, GET_PARAMETER"}, "")
	case "DESCRIBE":
		cam := camFromURI(rc.s.Hub, req.uri)
		if cam == nil {
			rc.reply(req, "404 Not Found", nil, "")
			return true
		}
		sdp, err := describe(cam)
		if err != nil {
			rc.reply(req, "503 Service Unavailable", nil, "")
			return true
		}
		rc.cam = cam
		base := strings.TrimRight(req.uri, "/") + "/"
		rc.reply(req, "200 OK", map[string]string{"Content-Type": "application/sdp", "Content-Base": base}, sdp)
	case "SETUP":
		if rc.cam == nil {
			rc.cam = camFromURI(rc.s.Hub, strings.TrimSuffix(strings.TrimSuffix(req.uri, "/trackID=0"), "/trackID=1"))
		}
		tr := req.hdr["transport"]
		if !strings.Contains(tr, "TCP") {
			// Clients such as ffmpeg/OBS/VLC retry over TCP after this.
			rc.reply(req, "461 Unsupported Transport", nil, "")
			return true
		}
		track := 0
		if strings.HasSuffix(req.uri, "trackID=1") {
			track = 1
		}
		ch := byte(track * 2)
		if i := strings.Index(tr, "interleaved="); i >= 0 {
			if n, err := strconv.Atoi(strings.SplitN(strings.SplitN(tr[i+12:], "-", 2)[0], ";", 2)[0]); err == nil {
				ch = byte(n)
			}
		}
		rc.chans[track] = ch
		rc.reply(req, "200 OK", map[string]string{
			"Transport": fmt.Sprintf("RTP/AVP/TCP;unicast;interleaved=%d-%d", ch, ch+1),
			"Session":   rc.session + ";timeout=60",
		}, "")
	case "PLAY":
		if rc.cam == nil || len(rc.chans) == 0 {
			rc.reply(req, "455 Method Not Valid in This State", nil, "")
			return true
		}
		rc.reply(req, "200 OK", map[string]string{"Session": rc.session, "Range": "npt=0.000-"}, "")
		if rc.playing == nil {
			rc.playing = make(chan struct{})
			go rc.pump(stop)
		}
	case "GET_PARAMETER", "SET_PARAMETER":
		rc.reply(req, "200 OK", map[string]string{"Session": rc.session}, "")
	case "TEARDOWN":
		rc.reply(req, "200 OK", nil, "")
		return false
	default:
		rc.reply(req, "501 Not Implemented", nil, "")
	}
	return true
}

func describe(cam *hub.Camera) (string, error) {
	info := cam.Info()
	if info.Video == nil || info.VideoConfig == nil {
		return "", fmt.Errorf("not streaming")
	}
	var ps h26x.ParamSets
	ps.Extract(info.Video.Codec, h26x.SplitAnnexB(info.VideoConfig))
	video, err := buildSDP(Track{Codec: info.Video.Codec, Params: ps})
	if err != nil {
		return "", err
	}
	sdp := strings.Replace(video, "s=sightline\r\n", "s=sightline "+cam.ID+"\r\n", 1)
	if info.Audio != nil && len(info.AudioConfig) >= 2 {
		sdp += fmt.Sprintf("m=audio 0 RTP/AVP 97\r\na=rtpmap:97 MPEG4-GENERIC/%d/%d\r\n"+
			"a=fmtp:97 streamtype=5;profile-level-id=1;mode=AAC-hbr;sizelength=13;indexlength=3;indexdeltalength=3;config=%s\r\n"+
			"a=control:trackID=1\r\n", info.Audio.SampleRate, info.Audio.Channels, hex.EncodeToString(info.AudioConfig))
	}
	return sdp, nil
}

var _ = base64.StdEncoding

// pump streams frames until the connection ends or the codec changes (the
// client then reconnects and gets a fresh SDP).
func (rc *rtspConn) pump(stop chan struct{}) {
	sub := rc.cam.Subscribe(512, true)
	defer sub.Close()
	defer rc.c.Close()
	info := rc.cam.Info()
	gen := info.Gen
	var ps h26x.ParamSets
	if info.Video != nil {
		ps.Extract(info.Video.Codec, h26x.SplitAnnexB(info.VideoConfig))
	}
	codec := "h264"
	if info.Video != nil {
		codec = info.Video.Codec
	}
	vp := packetizer{codec: codec, payloadType: 96, ssrc: randUint32(), seq: uint16(randUint32())}
	ap := packetizer{payloadType: 97, ssrc: randUint32(), seq: uint16(randUint32())}
	rate := 48000
	if info.Audio != nil {
		rate = info.Audio.SampleRate
	}
	vBase, aBase := randUint32(), randUint32()
	var t0 int64 = -1
	for {
		select {
		case <-stop:
			return
		case f := <-sub.C:
			if f.Event != nil {
				continue
			}
			if rc.cam.Info().Gen != gen {
				return
			}
			if f.Config {
				continue
			}
			if t0 < 0 {
				if f.Track != wire.TrackVideo || !f.Key {
					continue
				}
				t0 = f.PTS
			}
			rel := f.PTS - t0
			if rel < 0 {
				continue
			}
			var pkts [][]byte
			ch, ok := rc.chans[int(f.Track)]
			if !ok {
				continue
			}
			if f.Track == wire.TrackVideo {
				nalus := h26x.SplitAnnexB(f.Data)
				out := nalus[:0]
				for _, n := range nalus {
					if !h26x.IsAUD(codec, n) {
						out = append(out, n)
					}
				}
				if f.Key {
					out = h26x.PrependParams(codec, ps, out)
				}
				pkts = vp.packetize(out, vBase+uint32(rel*90/1000))
			} else {
				pkts = [][]byte{aacPacket(&ap, f.Data, aBase+uint32(rel*int64(rate)/1e6))}
			}
			rc.wmu.Lock()
			rc.c.SetWriteDeadline(time.Now().Add(5 * time.Second))
			var err error
			for _, p := range pkts {
				h := [4]byte{'$', ch, byte(len(p) >> 8), byte(len(p))}
				rc.bw.Write(h[:])
				if _, err = rc.bw.Write(p); err != nil {
					break
				}
			}
			if err == nil {
				err = rc.bw.Flush()
			}
			rc.wmu.Unlock()
			if err != nil {
				return
			}
		}
	}
}

// aacPacket builds one RFC 3640 (AAC-hbr) packet for one access unit.
func aacPacket(p *packetizer, au []byte, ts uint32) []byte {
	pkt := p.header(true, ts)
	n := len(au)
	pkt = append(pkt, 0, 16, byte(n>>5), byte(n<<3))
	return append(pkt, au...)
}
