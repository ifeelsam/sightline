package rtsp

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/ifeelsam/sightline/server/internal/h26x"
)

// reassemble reverses packetize for H.264 so tests can check bit-exactness.
func reassembleH264(t *testing.T, pkts [][]byte) [][]byte {
	var out [][]byte
	var cur []byte
	for _, p := range pkts {
		payload := p[12:]
		if payload[0]&0x1f == 28 {
			fu := payload[1]
			if fu&0x80 != 0 {
				cur = []byte{payload[0]&0xe0 | fu&0x1f}
			}
			cur = append(cur, payload[2:]...)
			if fu&0x40 != 0 {
				out = append(out, cur)
				cur = nil
			}
			continue
		}
		out = append(out, append([]byte(nil), payload...))
	}
	return out
}

func TestPacketizeH264RoundTrip(t *testing.T) {
	big := make([]byte, 5000)
	for i := range big {
		big[i] = byte(i * 7)
	}
	big[0] = 0x65
	small := []byte{0x67, 1, 2, 3}
	p := packetizer{codec: "h264", payloadType: 96, ssrc: 1}
	pkts := p.packetize([][]byte{small, big}, 9000)
	if len(pkts) < 6 {
		t.Fatalf("expected fragmentation, got %d packets", len(pkts))
	}
	for i, pkt := range pkts {
		if len(pkt) > 12+maxPayload {
			t.Fatalf("packet %d too large: %d", i, len(pkt))
		}
		marker := pkt[1]&0x80 != 0
		if marker != (i == len(pkts)-1) {
			t.Fatalf("marker bit wrong on packet %d", i)
		}
		if binary.BigEndian.Uint32(pkt[4:]) != 9000 {
			t.Fatal("timestamp")
		}
		if binary.BigEndian.Uint16(pkt[2:]) != uint16(i) {
			t.Fatal("sequence")
		}
	}
	got := reassembleH264(t, pkts)
	if len(got) != 2 || !bytes.Equal(got[0], small) || !bytes.Equal(got[1], big) {
		t.Fatal("reassembled NAL units differ from the input")
	}
}

func TestPacketizeH265Fragments(t *testing.T) {
	n := make([]byte, 3000)
	n[0], n[1] = 19<<1, 1 // IDR_W_RADL
	p := packetizer{codec: "h265", payloadType: 96}
	pkts := p.packetize([][]byte{n}, 0)
	var rebuilt []byte
	for i, pkt := range pkts {
		pl := pkt[12:]
		if (pl[0]>>1)&0x3f != 49 {
			t.Fatalf("packet %d is not an FU", i)
		}
		fu := pl[2]
		if fu&0x3f != 19 {
			t.Fatal("FU type")
		}
		if i == 0 {
			rebuilt = []byte{pl[0]&0x81 | (fu&0x3f)<<1, pl[1]}
		}
		rebuilt = append(rebuilt, pl[3:]...)
	}
	if !bytes.Equal(rebuilt, n) {
		t.Fatal("H.265 reassembly mismatch")
	}
}

func TestDigestAuthorization(t *testing.T) {
	c, err := parseChallenge(`Basic realm="x"` + "\n" + `Digest realm="IPCAM", nonce="abc123", algorithm="MD5"`)
	if err != nil || c.scheme != "digest" {
		t.Fatalf("challenge %+v %v", c, err)
	}
	got := c.authorization("ANNOUNCE", "rtsp://h/p", "user", "pass")
	// HA1=md5(user:IPCAM:pass) HA2=md5(ANNOUNCE:rtsp://h/p), response=md5(HA1:abc123:HA2)
	if !strings.Contains(got, `response="`) || !strings.Contains(got, `uri="rtsp://h/p"`) {
		t.Fatal(got)
	}
}

// fakeServer accepts one publisher, requires basic auth, and returns the RTP
// payloads it receives on channel 0.
func fakeServer(t *testing.T) (addr string, got chan []byte, sdp chan string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	got, sdp = make(chan []byte, 1000), make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		ln.Close()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		authed := false
		for {
			b, err := br.Peek(1)
			if err != nil {
				close(got)
				return
			}
			if b[0] == '$' {
				var h [4]byte
				io.ReadFull(br, h[:])
				buf := make([]byte, binary.BigEndian.Uint16(h[2:]))
				io.ReadFull(br, buf)
				if h[1] == 0 {
					got <- buf
				}
				continue
			}
			line, _ := br.ReadString('\n')
			method := strings.Fields(line)[0]
			hdr := map[string]string{}
			for {
				l, _ := br.ReadString('\n')
				l = strings.TrimSpace(l)
				if l == "" {
					break
				}
				k, v, _ := strings.Cut(l, ":")
				hdr[strings.ToLower(k)] = strings.TrimSpace(v)
			}
			var n int
			fmt.Sscan(hdr["content-length"], &n)
			body := make([]byte, n)
			io.ReadFull(br, body)
			if method == "ANNOUNCE" && !authed {
				if hdr["authorization"] != "Basic dTpw" { // u:p
					fmt.Fprintf(conn, "RTSP/1.0 401 Unauthorized\r\nCSeq: %s\r\nWWW-Authenticate: Basic realm=\"t\"\r\n\r\n", hdr["cseq"])
					continue
				}
				authed = true
				sdp <- string(body)
			}
			extra := ""
			if method == "SETUP" {
				extra = "Session: 12345678;timeout=60\r\nTransport: " + hdr["transport"] + "\r\n"
			}
			fmt.Fprintf(conn, "RTSP/1.0 200 OK\r\nCSeq: %s\r\n%s\r\n", hdr["cseq"], extra)
			if method == "TEARDOWN" {
				close(got)
				return
			}
		}
	}()
	return ln.Addr().String(), got, sdp
}

func TestPublisherAgainstFakeServer(t *testing.T) {
	addr, got, sdp := fakeServer(t)
	params := h26x.ParamSets{SPS: []byte{0x67, 0x64, 0x00, 0x28, 0xac}, PPS: []byte{0x68, 0xee, 0x3c, 0x80}}
	p, err := Dial("rtsp://u:p@"+addr+"/sightline", Track{Codec: "h264", Params: params}, 2*time.Second, "test")
	if err != nil {
		t.Fatal(err)
	}
	s := <-sdp
	if !strings.Contains(s, "profile-level-id=640028") || !strings.Contains(s, "sprop-parameter-sets=Z2QAKKw=,aO48gA==") {
		t.Fatalf("sdp: %s", s)
	}
	if err := p.WriteAU([][]byte{params.SPS, params.PPS, {0x65, 9, 9}}, 1234); err != nil {
		t.Fatal(err)
	}
	p.Close()
	var payloads [][]byte
	timeout := time.After(2 * time.Second)
	for done := false; !done; {
		select {
		case b, ok := <-got:
			if !ok {
				done = true
				break
			}
			payloads = append(payloads, b)
		case <-timeout:
			t.Fatal("timed out")
		}
	}
	if len(payloads) != 3 || !bytes.Equal(payloads[2][12:], []byte{0x65, 9, 9}) {
		t.Fatalf("received %x", payloads)
	}
}
