// Package rtsp is a small RTSP publisher (ANNOUNCE/SETUP/RECORD over
// interleaved TCP) for one H.264 or H.265 track. TCP is used so that no frame
// is lost between the relay and the media server: loss is not an option for a
// stream that is meant to be passed through unchanged.
package rtsp

import (
	"bufio"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ifeelsam/sightline/server/internal/h26x"
)

// Track describes the published video.
type Track struct {
	Codec  string // h264 or h265
	Params h26x.ParamSets
}

// Publisher is one RECORD session.
type Publisher struct {
	conn         net.Conn
	br           *bufio.Reader
	bw           *bufio.Writer
	writeTimeout time.Duration
	baseURL      string
	user, pass   string
	auth         *challenge
	cseq         int
	session      string
	userAgent    string

	mu       sync.Mutex
	pk       packetizer
	lastTS   uint32
	lastWall time.Time
	lastSR   time.Time

	done    chan struct{}
	errOnce sync.Once
	err     error
}

// Dial connects to rawURL and starts recording the track.
func Dial(rawURL string, track Track, writeTimeout time.Duration, userAgent string) (*Publisher, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "rtsp" {
		return nil, fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "554")
	}
	p := &Publisher{writeTimeout: writeTimeout, userAgent: userAgent, done: make(chan struct{})}
	if u.User != nil {
		p.user = u.User.Username()
		p.pass, _ = u.User.Password()
		u.User = nil
	}
	p.baseURL = strings.TrimRight(u.String(), "/")
	p.conn, err = net.DialTimeout("tcp", host, writeTimeout)
	if err != nil {
		return nil, err
	}
	p.br = bufio.NewReaderSize(p.conn, 64<<10)
	p.bw = bufio.NewWriterSize(p.conn, 256<<10)

	p.pk = packetizer{codec: track.Codec, payloadType: 96, ssrc: randUint32(), seq: uint16(randUint32())}

	sdp, err := buildSDP(track)
	if err != nil {
		p.conn.Close()
		return nil, err
	}
	if err := p.handshake(sdp); err != nil {
		p.conn.Close()
		return nil, err
	}
	go p.readLoop()
	return p, nil
}

func (p *Publisher) handshake(sdp string) error {
	if _, err := p.do("ANNOUNCE", p.baseURL, map[string]string{"Content-Type": "application/sdp"}, sdp); err != nil {
		return fmt.Errorf("ANNOUNCE: %w", err)
	}
	res, err := p.do("SETUP", p.baseURL+"/trackID=0", map[string]string{
		"Transport": "RTP/AVP/TCP;unicast;interleaved=0-1;mode=record",
	}, "")
	if err != nil {
		return fmt.Errorf("SETUP: %w", err)
	}
	p.session, _, _ = strings.Cut(res.header["session"], ";")
	p.session = strings.TrimSpace(p.session)
	if _, err := p.do("RECORD", p.baseURL, map[string]string{"Range": "npt=0.000-"}, ""); err != nil {
		return fmt.Errorf("RECORD: %w", err)
	}
	return nil
}

type response struct {
	status int
	reason string
	header map[string]string // lower-case keys; repeated headers joined with "\n"
	body   []byte
}

// do sends a request and waits for its response, answering one auth challenge.
func (p *Publisher) do(method, uri string, hdr map[string]string, body string) (*response, error) {
	for attempt := 0; attempt < 2; attempt++ {
		p.conn.SetDeadline(time.Now().Add(p.writeTimeout))
		if err := p.send(method, uri, hdr, body); err != nil {
			return nil, err
		}
		res, err := readResponse(p.br)
		p.conn.SetDeadline(time.Time{})
		if err != nil {
			return nil, err
		}
		if res.status == 401 && attempt == 0 && p.user != "" {
			c, err := parseChallenge(res.header["www-authenticate"])
			if err != nil {
				return nil, err
			}
			p.auth = c
			continue
		}
		if res.status != 200 {
			if res.status == 401 {
				return nil, errors.New("401 unauthorized (check the user and password in publish.url)")
			}
			return nil, fmt.Errorf("server answered %d %s", res.status, res.reason)
		}
		return res, nil
	}
	return nil, errors.New("authentication failed")
}

func (p *Publisher) send(method, uri string, hdr map[string]string, body string) error {
	p.cseq++
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s RTSP/1.0\r\nCSeq: %d\r\nUser-Agent: %s\r\n", method, uri, p.cseq, p.userAgent)
	if p.session != "" {
		fmt.Fprintf(&b, "Session: %s\r\n", p.session)
	}
	if p.auth != nil {
		fmt.Fprintf(&b, "Authorization: %s\r\n", p.auth.authorization(method, uri, p.user, p.pass))
	}
	for k, v := range hdr {
		fmt.Fprintf(&b, "%s: %s\r\n", k, v)
	}
	if body != "" {
		fmt.Fprintf(&b, "Content-Length: %d\r\n", len(body))
	}
	b.WriteString("\r\n")
	b.WriteString(body)
	if _, err := p.bw.WriteString(b.String()); err != nil {
		return err
	}
	return p.bw.Flush()
}

func readResponse(br *bufio.Reader) (*response, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return nil, err
	}
	parts := strings.SplitN(strings.TrimSpace(line), " ", 3)
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "RTSP/") {
		return nil, fmt.Errorf("malformed RTSP status line %q", strings.TrimSpace(line))
	}
	status, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, fmt.Errorf("malformed RTSP status %q", parts[1])
	}
	res := &response{status: status, header: map[string]string{}}
	if len(parts) == 3 {
		res.reason = parts[2]
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		if prev, ok := res.header[k]; ok {
			v = prev + "\n" + v
		}
		res.header[k] = v
	}
	if cl := res.header["content-length"]; cl != "" {
		n, err := strconv.Atoi(cl)
		if err != nil || n < 0 || n > 1<<20 {
			return nil, fmt.Errorf("invalid Content-Length %q", cl)
		}
		res.body = make([]byte, n)
		if _, err := io.ReadFull(br, res.body); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// readLoop drains what the server sends while recording (RTCP receiver
// reports, keepalive answers) and notices when the connection dies.
func (p *Publisher) readLoop() {
	for {
		b, err := p.br.Peek(1)
		if err != nil {
			p.fail(fmt.Errorf("media server connection lost: %w", err))
			return
		}
		if b[0] == '$' {
			var h [4]byte
			if _, err := io.ReadFull(p.br, h[:]); err != nil {
				p.fail(err)
				return
			}
			if _, err := p.br.Discard(int(binary.BigEndian.Uint16(h[2:]))); err != nil {
				p.fail(err)
				return
			}
			continue
		}
		res, err := readResponse(p.br)
		if err != nil {
			p.fail(fmt.Errorf("media server connection lost: %w", err))
			return
		}
		if res.status != 200 {
			p.fail(fmt.Errorf("media server answered %d %s", res.status, res.reason))
			return
		}
	}
}

func (p *Publisher) fail(err error) {
	p.errOnce.Do(func() {
		p.err = err
		close(p.done)
		p.conn.Close()
	})
}

// Done is closed when the session ends; Err then explains why.
func (p *Publisher) Done() <-chan struct{} { return p.done }

func (p *Publisher) Err() error {
	select {
	case <-p.done:
		return p.err
	default:
		return nil
	}
}

// WriteAU sends one access unit with the given 90 kHz RTP timestamp.
func (p *Publisher) WriteAU(nalus [][]byte, ts uint32) error {
	if err := p.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.conn.SetWriteDeadline(now.Add(p.writeTimeout))
	p.lastTS, p.lastWall = ts, now
	// The sender report goes before the frame it describes, so receivers can
	// map RTP time to wall time from the very first frame.
	if now.Sub(p.lastSR) >= 5*time.Second {
		p.lastSR = now
		if err := p.writeInterleaved(1, p.senderReport(now)); err != nil {
			p.fail(err)
			return err
		}
	}
	for _, pkt := range p.pk.packetize(nalus, ts) {
		if err := p.writeInterleaved(0, pkt); err != nil {
			p.fail(err)
			return err
		}
	}
	if err := p.bw.Flush(); err != nil {
		p.fail(err)
		return err
	}
	return nil
}

func (p *Publisher) writeInterleaved(channel byte, pkt []byte) error {
	if len(pkt) > 0xffff {
		return errors.New("RTP packet too large")
	}
	h := [4]byte{'$', channel, byte(len(pkt) >> 8), byte(len(pkt))}
	if _, err := p.bw.Write(h[:]); err != nil {
		return err
	}
	_, err := p.bw.Write(pkt)
	return err
}

// senderReport maps the latest RTP timestamp to wall-clock time (RFC 3550).
func (p *Publisher) senderReport(now time.Time) []byte {
	const ntpEpochOffset = 2208988800
	b := make([]byte, 28)
	b[0], b[1] = 0x80, 200
	binary.BigEndian.PutUint16(b[2:], 6)
	binary.BigEndian.PutUint32(b[4:], p.pk.ssrc)
	sec := uint64(now.Unix()) + ntpEpochOffset
	frac := uint64(now.Nanosecond()) << 32 / 1e9
	binary.BigEndian.PutUint32(b[8:], uint32(sec))
	binary.BigEndian.PutUint32(b[12:], uint32(frac))
	binary.BigEndian.PutUint32(b[16:], p.lastTS)
	binary.BigEndian.PutUint32(b[20:], p.pk.packets)
	binary.BigEndian.PutUint32(b[24:], p.pk.octets)
	return b
}

// Close tears the session down.
func (p *Publisher) Close() error {
	p.mu.Lock()
	if p.Err() == nil {
		p.conn.SetWriteDeadline(time.Now().Add(time.Second))
		_ = p.send("TEARDOWN", p.baseURL, nil, "")
	}
	p.mu.Unlock()
	p.fail(errors.New("closed"))
	return nil
}

func buildSDP(t Track) (string, error) {
	if !t.Params.Complete(t.Codec) {
		return "", errors.New("missing codec parameter sets")
	}
	var fmtp string
	b64 := base64.StdEncoding.EncodeToString
	switch t.Codec {
	case "h264":
		if len(t.Params.SPS) < 4 {
			return "", errors.New("SPS too short")
		}
		fmtp = fmt.Sprintf("a=rtpmap:96 H264/90000\r\na=fmtp:96 packetization-mode=1;profile-level-id=%s;sprop-parameter-sets=%s,%s\r\n",
			hex.EncodeToString(t.Params.SPS[1:4]), b64(t.Params.SPS), b64(t.Params.PPS))
	case "h265":
		fmtp = fmt.Sprintf("a=rtpmap:96 H265/90000\r\na=fmtp:96 sprop-vps=%s;sprop-sps=%s;sprop-pps=%s\r\n",
			b64(t.Params.VPS), b64(t.Params.SPS), b64(t.Params.PPS))
	default:
		return "", fmt.Errorf("unsupported codec %q", t.Codec)
	}
	return "v=0\r\n" +
		"o=- 0 0 IN IP4 127.0.0.1\r\n" +
		"s=sightline\r\n" +
		"c=IN IP4 0.0.0.0\r\n" +
		"t=0 0\r\n" +
		"m=video 0 RTP/AVP 96\r\n" +
		fmtp +
		"a=control:trackID=0\r\n", nil
}

// challenge is a parsed WWW-Authenticate header.
type challenge struct {
	scheme, realm, nonce, opaque, qop, algorithm string
	nc                                           int
}

func parseChallenge(headers string) (*challenge, error) {
	var basic *challenge
	for _, h := range strings.Split(headers, "\n") {
		scheme, rest, _ := strings.Cut(strings.TrimSpace(h), " ")
		c := &challenge{scheme: strings.ToLower(scheme)}
		for _, kv := range splitParams(rest) {
			k, v, _ := strings.Cut(kv, "=")
			v = strings.Trim(strings.TrimSpace(v), `"`)
			switch strings.ToLower(strings.TrimSpace(k)) {
			case "realm":
				c.realm = v
			case "nonce":
				c.nonce = v
			case "opaque":
				c.opaque = v
			case "qop":
				c.qop = v
			case "algorithm":
				c.algorithm = v
			}
		}
		switch c.scheme {
		case "digest":
			if c.algorithm != "" && !strings.EqualFold(c.algorithm, "MD5") {
				continue
			}
			return c, nil
		case "basic":
			basic = c
		}
	}
	if basic != nil {
		return basic, nil
	}
	return nil, errors.New("server requires an unsupported authentication method")
}

// splitParams splits a comma-separated parameter list, respecting quotes.
func splitParams(s string) []string {
	var out []string
	var cur strings.Builder
	quoted := false
	for _, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
			cur.WriteRune(r)
		case r == ',' && !quoted:
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func (c *challenge) authorization(method, uri, user, pass string) string {
	if c.scheme == "basic" {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	}
	h := func(s string) string { sum := md5.Sum([]byte(s)); return hex.EncodeToString(sum[:]) }
	ha1 := h(user + ":" + c.realm + ":" + pass)
	ha2 := h(method + ":" + uri)
	v := fmt.Sprintf(`Digest username="%s", realm="%s", nonce="%s", uri="%s"`, user, c.realm, c.nonce, uri)
	if strings.Contains(c.qop, "auth") {
		c.nc++
		nc := fmt.Sprintf("%08x", c.nc)
		cnonce := fmt.Sprintf("%08x", randUint32())
		v += fmt.Sprintf(`, response="%s", qop=auth, nc=%s, cnonce="%s"`, h(ha1+":"+c.nonce+":"+nc+":"+cnonce+":auth:"+ha2), nc, cnonce)
	} else {
		v += fmt.Sprintf(`, response="%s"`, h(ha1+":"+c.nonce+":"+ha2))
	}
	if c.opaque != "" {
		v += fmt.Sprintf(`, opaque="%s"`, c.opaque)
	}
	return v
}

func randUint32() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:])
}
