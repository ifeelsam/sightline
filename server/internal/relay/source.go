package relay

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ifeelsam/sightline/server/internal/adb"
	"github.com/ifeelsam/sightline/server/internal/scrcpy"
)

// stream is an open camera stream from some source.
type stream struct {
	dmx     *scrcpy.Demuxer
	closeFn func()
	once    sync.Once
	logs    *logRing
	exited  <-chan struct{} // closed when the phone-side server exits (nil for test sources)
}

func (s *stream) close() { s.once.Do(s.closeFn) }

// detail adds the phone-side server log to an error, which is where messages
// such as "camera size not supported" appear.
func (s *stream) detail(err error) error {
	if s.logs == nil {
		return err
	}
	if tail := s.logs.errors(); tail != "" {
		return fmt.Errorf("%w (phone says: %s)", err, tail)
	}
	return err
}

// deadlineReader refreshes the read deadline before every read, so a stream
// that stops delivering frames fails instead of hanging.
type deadlineReader struct {
	conn    net.Conn
	timeout time.Duration
}

func (d deadlineReader) Read(p []byte) (int, error) {
	d.conn.SetReadDeadline(time.Now().Add(d.timeout))
	return d.conn.Read(p)
}

// openADB pushes the server, starts the camera on the phone and connects to it.
func (r *Relay) openADB(ctx context.Context, c candidate) (*stream, error) {
	client := r.adb
	if err := EnsureServer(ctx, client, c.ADBSerial); err != nil {
		return nil, err
	}

	scid := randomSCID()
	port, err := client.Forward(ctx, c.ADBSerial, scrcpy.SocketName(scid))
	if err != nil {
		return nil, err
	}

	opts := r.cameraOptions(c.Transport == adb.Wireless)
	shellCtx, cancelShell := context.WithCancel(context.Background())
	logs := newLogRing(40)
	cmd, err := client.Shell(shellCtx, c.ADBSerial, scrcpy.StreamCommand(scid, opts), logs)
	if err != nil {
		cancelShell()
		client.RemoveForward(c.ADBSerial, port)
		return nil, err
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()

	cleanup := func(conn net.Conn) func() {
		return func() {
			if conn != nil {
				conn.Close()
			}
			cancelShell()
			<-exited
			client.RemoveForward(c.ADBSerial, port)
		}
	}

	conn, err := dialServer(ctx, "127.0.0.1:"+strconv.Itoa(port), exited, 15*time.Second)
	if err != nil {
		cleanup(nil)()
		if tail := logs.errors(); tail != "" {
			return nil, fmt.Errorf("%w (phone says: %s)", err, tail)
		}
		return nil, err
	}
	// The codec id arrives once the camera is open and the encoder started.
	dmx, err := scrcpy.NewDemuxer(deadlineReader{conn, max(r.cfg.Relay.StallTimeout, 10*time.Second)}, false)
	if err != nil {
		cleanup(conn)()
		if tail := logs.errors(); tail != "" {
			return nil, fmt.Errorf("%w (phone says: %s)", err, tail)
		}
		return nil, err
	}
	dmx = rebind(dmx, deadlineReader{conn, r.cfg.Relay.StallTimeout})
	s := &stream{dmx: dmx, closeFn: cleanup(conn), logs: logs, exited: exited}
	// If the phone-side server dies, unblock the reader immediately.
	go func() { <-exited; conn.Close() }()
	return s, nil
}

// dialServer connects through the adb forward. Until the server is listening,
// adb accepts the TCP connection and then closes it, so the dummy byte is what
// proves the server is there.
func dialServer(ctx context.Context, addr string, exited <-chan struct{}, timeout time.Duration) (net.Conn, error) {
	deadline := time.Now().Add(timeout)
	for {
		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err == nil {
			conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			var b [1]byte
			if _, err = io.ReadFull(conn, b[:]); err == nil {
				conn.SetReadDeadline(time.Time{})
				return conn, nil
			}
			conn.Close()
		}
		select {
		case <-exited:
			return nil, errors.New("the camera server on the phone exited before streaming")
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return nil, errors.New("timed out waiting for the camera server on the phone")
		}
	}
}

// openTCP connects to a raw scrcpy-format stream (used for testing without a
// phone, e.g. with the bundled fake-phone tool).
func (r *Relay) openTCP(ctx context.Context, addr string) (*stream, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	dmx, err := scrcpy.NewDemuxer(deadlineReader{conn, max(r.cfg.Relay.StallTimeout, 10*time.Second)}, true)
	if err != nil {
		conn.Close()
		return nil, err
	}
	dmx = rebind(dmx, deadlineReader{conn, r.cfg.Relay.StallTimeout})
	return &stream{dmx: dmx, closeFn: func() { conn.Close() }}, nil
}

// rebind keeps the demuxer state but swaps the reader (to tighten the
// deadline after the slower start-up phase).
func rebind(d *scrcpy.Demuxer, r io.Reader) *scrcpy.Demuxer {
	return scrcpy.Rebind(d, r)
}

func randomSCID() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:]) & 0x7fffffff
}

func (r *Relay) cameraOptions(wireless bool) scrcpy.CameraOptions {
	c := r.cfg.Camera
	return scrcpy.CameraOptions{
		ID: c.ID, Facing: c.Facing, Size: c.Size, FPS: c.FPS, Codec: c.Codec,
		Bitrate: c.Bitrate(wireless), KeyframeInterval: c.KeyframeInterval, BitrateMode: c.BitrateMode,
	}
}

// logRing keeps the last lines written by the phone-side server.
type logRing struct {
	mu    sync.Mutex
	lines []string
	max   int
	part  string
}

func newLogRing(n int) *logRing { return &logRing{max: n} }

func (l *logRing) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	data := l.part + string(p)
	parts := strings.Split(data, "\n")
	l.part = parts[len(parts)-1]
	for _, line := range parts[:len(parts)-1] {
		if line = strings.TrimSpace(line); line != "" {
			l.lines = append(l.lines, line)
		}
	}
	if len(l.lines) > l.max {
		l.lines = l.lines[len(l.lines)-l.max:]
	}
	return len(p), nil
}

// errors returns the server's WARN/ERROR lines (or the last line).
func (l *logRing) errors() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range l.lines {
		if strings.Contains(line, "ERROR") || strings.Contains(line, "WARN") || strings.Contains(line, "Exception") {
			out = append(out, strings.TrimPrefix(line, "[server] "))
		}
	}
	if len(out) == 0 && len(l.lines) > 0 && !strings.Contains(l.lines[len(l.lines)-1], "INFO") {
		out = append(out, l.lines[len(l.lines)-1])
	}
	if len(out) > 3 {
		out = out[len(out)-3:]
	}
	return strings.Join(out, " | ")
}
