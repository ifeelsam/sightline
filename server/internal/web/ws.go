package web

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Minimal RFC 6455 server: the hub only sends; client messages are read to
// answer pings and notice the close.
type wsConn struct {
	c  net.Conn
	br *bufio.Reader
	mu sync.Mutex
	bw *bufio.Writer
}

func sameHost(origin string, hosts ...string) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && slices.ContainsFunc(hosts, func(h string) bool { return strings.EqualFold(h, u.Host) })
}

func upgrade(w http.ResponseWriter, r *http.Request) (*wsConn, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || r.Header.Get("Sec-WebSocket-Key") == "" {
		http.Error(w, "websocket expected", http.StatusBadRequest)
		return nil, errors.New("not a websocket request")
	}
	// Browsers let any web site open a WebSocket to a homelab address, so check
	// where the page came from. Other programs send no Origin.
	if o := r.Header.Get("Origin"); o != "" && !sameHost(o, r.Host, r.Header.Get("X-Forwarded-Host")) {
		http.Error(w, "not allowed from another web site", http.StatusForbidden)
		return nil, errors.New("websocket from another web site")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, errors.New("hijacking unsupported")
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
		base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n"
	if _, err := conn.Write([]byte(resp)); err != nil {
		conn.Close()
		return nil, err
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		tc.SetNoDelay(true)
	}
	return &wsConn{c: conn, br: rw.Reader, bw: bufio.NewWriterSize(conn, 64<<10)}, nil
}

const (
	opText   = 1
	opBinary = 2
	opClose  = 8
	opPing   = 9
	opPong   = 10
)

func (ws *wsConn) write(op byte, parts ...[]byte) error {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	var h [10]byte
	h[0] = 0x80 | op
	hl := 2
	switch {
	case n < 126:
		h[1] = byte(n)
	case n < 1<<16:
		h[1] = 126
		binary.BigEndian.PutUint16(h[2:], uint16(n))
		hl = 4
	default:
		h[1] = 127
		binary.BigEndian.PutUint64(h[2:], uint64(n))
		hl = 10
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	ws.c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := ws.bw.Write(h[:hl]); err != nil {
		return err
	}
	for _, p := range parts {
		if _, err := ws.bw.Write(p); err != nil {
			return err
		}
	}
	return ws.bw.Flush()
}

// readLoop handles control frames and returns when the client goes away.
func (ws *wsConn) readLoop() error {
	for {
		var h [2]byte
		if _, err := io.ReadFull(ws.br, h[:]); err != nil {
			return err
		}
		op := h[0] & 0xf
		n := uint64(h[1] & 0x7f)
		switch n {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(ws.br, b[:]); err != nil {
				return err
			}
			n = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(ws.br, b[:]); err != nil {
				return err
			}
			n = binary.BigEndian.Uint64(b[:])
		}
		if n > 1<<20 {
			return errors.New("client frame too large")
		}
		var mask [4]byte
		if h[1]&0x80 != 0 {
			if _, err := io.ReadFull(ws.br, mask[:]); err != nil {
				return err
			}
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(ws.br, p); err != nil {
			return err
		}
		for i := range p {
			p[i] ^= mask[i%4]
		}
		switch op {
		case opClose:
			ws.write(opClose, p)
			return io.EOF
		case opPing:
			ws.write(opPong, p)
		}
	}
}

func (ws *wsConn) close() { ws.c.Close() }
