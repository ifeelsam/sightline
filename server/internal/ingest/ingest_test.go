package ingest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ifeelsam/sightline/server/internal/camclient"
	"github.com/ifeelsam/sightline/server/internal/hub"
	"github.com/ifeelsam/sightline/server/internal/wire"
)

// killable wraps dialing so the test can cut a path like a pulled cable.
type killable struct {
	mu    sync.Mutex
	conns []net.Conn
	down  bool
}

func (k *killable) dial(addr string) func(ctx context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		k.mu.Lock()
		down := k.down
		k.mu.Unlock()
		if down {
			return nil, io.ErrClosedPipe
		}
		var d net.Dialer
		c, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			k.mu.Lock()
			k.conns = append(k.conns, c)
			k.mu.Unlock()
		}
		return c, err
	}
}

func (k *killable) cut(down bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.down = down
	if down {
		for _, c := range k.conns {
			c.Close()
		}
		k.conns = nil
	}
}

func TestFailoverLosesNoFrames(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := hub.New()
	dir := t.TempDir()
	srv, err := New(Config{HubName: "test", PIN: "4321", DataDir: dir, FilesDir: dir}, h, log)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go srv.Serve(ln)

	usb, wifi := &killable{}, &killable{}
	cam := camclient.New(camclient.Config{DeviceID: "dev-1", Name: "Test", Platform: "test", PIN: "4321", Log: log})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go cam.Run(ctx, []camclient.Dialer{
		{Path: wire.PathADB, Dial: usb.dial(ln.Addr().String())},
		{Path: wire.PathWiFi, Dial: wifi.dial(ln.Addr().String())},
	})
	waitFor(t, func() bool { return cam.Primary() == wire.PathADB })

	c := h.Get("default")
	sub := c.Subscribe(4096, false)
	defer sub.Close()
	cam.SetStreams(wire.Streams{Video: &wire.VideoInfo{Codec: "h264", Width: 640, Height: 360, FPS: 100}})
	cam.Publish(wire.TrackVideo, wire.KindConfig, 0, 0, []byte{0, 0, 0, 1, 0x67, 1})

	const frames = 600
	go func() {
		for i := 0; i < frames; i++ {
			flags := byte(0)
			if i%30 == 0 {
				flags = wire.FlagKey
			}
			cam.Publish(wire.TrackVideo, wire.KindFrame, flags, int64(i)*10_000, make([]byte, 2000))
			if i == 200 {
				usb.cut(true) // pull the USB cable
			}
			if i == 400 {
				usb.cut(false) // plug it back in
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	gen := -1
	next := int64(0)
	deadline := time.After(20 * time.Second)
	for next < frames {
		select {
		case f := <-sub.C:
			if f.Event != nil || f.Config {
				continue
			}
			if f.PTS != next*10_000 {
				t.Fatalf("frame %d missing or out of order (got pts %d)", next, f.PTS)
			}
			if gen < 0 {
				gen = c.Info().Gen
			}
			next++
		case <-deadline:
			t.Fatalf("only %d of %d frames arrived", next, frames)
		}
	}
	if g := c.Info().Gen; g != gen {
		t.Fatalf("switching paths restarted viewers and recordings (gen %d -> %d)", gen, g)
	}
	if cam.Switches < 3 {
		t.Fatalf("expected usb -> wifi -> usb switches, got %d", cam.Switches)
	}
	if cam.Primary() != wire.PathADB {
		t.Fatalf("did not fail back to USB (primary=%s)", cam.Primary())
	}
}

func TestWiFiNeedsPairing(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	srv, _ := New(Config{HubName: "test", PIN: "4321", DataDir: dir, FilesDir: dir}, hub.New(), log)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go srv.Serve(ln)
	// Claims to be wifi without PIN or token: refused.
	conn, _ := net.Dial("tcp", ln.Addr().String())
	w, r := wire.NewWriter(conn), wire.NewReader(conn)
	w.WriteJSON(wire.THello, wire.Hello{Proto: 1, DeviceID: "x", PathID: "p", Path: wire.PathWiFi})
	msg, err := r.Read()
	if err != nil || msg.Type != wire.TBye {
		t.Fatalf("expected BYE, got %v %v", msg.Type, err)
	}
	try := func(pin string) byte {
		conn, _ := net.Dial("tcp", ln.Addr().String())
		defer conn.Close()
		wire.NewWriter(conn).WriteJSON(wire.THello, wire.Hello{Proto: 1, DeviceID: "x", PathID: "p", Path: wire.PathWiFi, PIN: pin})
		msg, _ := wire.NewReader(conn).Read()
		return msg.Type
	}
	for range 5 {
		if try("0000") != wire.TBye {
			t.Fatal("accepted a wrong PIN")
		}
	}
	if try("4321") != wire.TBye {
		t.Fatal("PIN guessing is not limited")
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

// USB and Wi-Fi often connect in the same instant (hub restart, app start).
// Whatever the order, the camera must settle on USB and its frames must arrive.
func TestPathsConnectingAtOnceSettleOnUSB(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := hub.New()
	dir := t.TempDir()
	srv, err := New(Config{HubName: "test", PIN: "4321", DataDir: dir, FilesDir: dir}, h, log)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go srv.Serve(ln)
	for i := range 100 {
		id := fmt.Sprintf("dev-%d", i)
		cam := camclient.New(camclient.Config{DeviceID: id, Name: id, Platform: "test", PIN: "4321", Log: log})
		ctx, cancel := context.WithCancel(context.Background())
		k := &killable{}
		go cam.Run(ctx, []camclient.Dialer{
			{Path: wire.PathWiFi, Dial: k.dial(ln.Addr().String())},
			{Path: wire.PathADB, Dial: k.dial(ln.Addr().String())},
		})
		waitFor(t, func() bool { return len(srv.Paths(shortID(id))) == 2 })
		time.Sleep(5 * time.Millisecond) // let the last role message land
		waitFor(t, func() bool { return cam.Primary() == wire.PathADB })
		cancel()
	}
}

func TestPathsPairingAtOnceShareAToken(t *testing.T) {
	p, err := loadPairings(filepath.Join(t.TempDir(), "pairings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if a, b := p.issue("dev", "Phone"), p.issue("dev", "Phone"); a != b || !p.valid("dev", a) {
		t.Fatal("the second path invalidated the first path's token")
	}
}

func TestUnpairAndShutdown(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	srv, _ := New(Config{HubName: "test", HubID: "abc", PIN: "4321", DataDir: dir, FilesDir: dir}, hub.New(), log)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go srv.Serve(ln)
	connect := func(path, pin, token string) (*wire.Reader, wire.Welcome, wire.Msg) {
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		wire.NewWriter(conn).WriteJSON(wire.THello, wire.Hello{Proto: 1, DeviceID: "phone", PathID: path, Path: path, PIN: pin, Token: token})
		r := wire.NewReader(conn)
		m, err := r.Read()
		if err != nil {
			t.Fatal(err)
		}
		var w wire.Welcome
		json.Unmarshal(m.Payload, &w)
		return r, w, m
	}
	untilBye := func(r *wire.Reader) bool {
		for {
			m, err := r.Read()
			if err != nil {
				return false
			}
			if m.Type == wire.TBye {
				return true
			}
		}
	}
	wifi, welcome, _ := connect(wire.PathWiFi, "4321", "")
	if welcome.HubID != "abc" || welcome.Token == "" {
		t.Fatalf("welcome: %+v", welcome)
	}
	ps := srv.Pairings()
	if len(ps) != 1 || ps[0].ID != welcome.CameraID {
		t.Fatalf("pairings: %+v", ps)
	}
	if srv.Unpair("nobody") || !srv.Unpair(ps[0].ID) {
		t.Fatal("unpair")
	}
	if !untilBye(wifi) {
		t.Fatal("the removed phone was not told")
	}
	if _, _, m := connect(wire.PathWiFi, "", welcome.Token); m.Type != wire.TBye {
		t.Fatal("a removed phone got back in with its old token")
	}
	usb, _, _ := connect(wire.PathADB, "", "")
	srv.Shutdown()
	if !untilBye(usb) {
		t.Fatal("no goodbye on shutdown")
	}
}
