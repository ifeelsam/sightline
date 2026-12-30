package web

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ifeelsam/sightline/server/internal/hub"
	"github.com/ifeelsam/sightline/server/internal/record"
	"github.com/ifeelsam/sightline/server/internal/wire"
)

func newServer(t *testing.T, pin string) (*Server, *hub.Hub) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := hub.New()
	return New(Config{Name: "test", PIN: pin, SecretDir: t.TempDir()}, h, record.NewManager(t.TempDir(), 0, log), nil, log), h
}

// do sends one request from the given client IP and returns status and body.
func do(s *Server, method, path, body, ip string, cookies ...*http.Cookie) (int, string, []*http.Cookie) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = ip + ":1234"
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w.Code, w.Body.String(), w.Result().Cookies()
}

func TestSessionCookie(t *testing.T) {
	s, _ := newServer(t, "4321")
	other, _ := newServer(t, "4321")
	future, past := time.Now().Add(time.Hour).Unix(), time.Now().Add(-time.Hour).Unix()
	good := s.sign(future)
	_, sig, _ := strings.Cut(good, ".")
	for name, tc := range map[string]struct {
		value string
		want  bool
	}{
		"valid":            {good, true},
		"expired":          {s.sign(past), false},
		"extended expiry":  {fmt.Sprintf("%d.%s", future+9999, sig), false},
		"another hub's":    {other.sign(future), false},
		"no signature":     {fmt.Sprint(future), false},
		"empty signature":  {fmt.Sprintf("%d.", future), false},
		"garbage":          {"x.y", false},
		"trailing garbage": {good + "0", false},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(&http.Cookie{Name: cookieName, Value: tc.value})
		if got := s.authed(r); got != tc.want {
			t.Errorf("%s: authed = %v", name, got)
		}
	}
	if s.authed(httptest.NewRequest("GET", "/", nil)) {
		t.Error("authed without a cookie")
	}
	// A restarted hub keeps its secret, so people stay logged in.
	again := New(s.cfg, s.hub, s.rec, nil, s.log)
	if again.sign(future) != good {
		t.Error("restart changed the signing secret")
	}
}

func TestLoginUnlocksControls(t *testing.T) {
	s, _ := newServer(t, "4321")
	code, _, cookies := do(s, "POST", "/api/login", `{"pin":"4321"}`, "10.0.0.1")
	if code != 200 || len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("login: %d %+v", code, cookies)
	}
	if code, _, _ := do(s, "POST", "/api/cameras/x/control", `{}`, "10.0.0.1", cookies[0]); code != 404 {
		t.Fatalf("logged in, unknown camera: got %d", code)
	}
}

func TestEveryChangeNeedsThePIN(t *testing.T) {
	routes := [][2]string{{"POST", "/api/cameras/cam/control"}, {"POST", "/api/cameras/cam/record"},
		{"POST", "/api/cameras/cam/snapshot"}, {"DELETE", "/api/recordings/cam/a.mp4"},
		{"DELETE", "/api/pairings/cam"}}
	locked, _ := newServer(t, "4321")
	open, _ := newServer(t, "")
	for _, r := range routes {
		if code, body, _ := do(locked, r[0], r[1], `{}`, "10.0.0.1"); code != 401 || !strings.Contains(body, "PIN") {
			t.Errorf("%s %s without PIN: %d %s", r[0], r[1], code, body)
		}
		if code, _, _ := do(open, r[0], r[1], `{}`, "10.0.0.1"); code != 404 {
			t.Errorf("%s %s with the PIN turned off: got %d, want 404", r[0], r[1], code)
		}
	}
}

func TestWrongPINsAreRateLimitedPerAddress(t *testing.T) {
	s, _ := newServer(t, "4321")
	for i := range 5 {
		if code, _, _ := do(s, "POST", "/api/login", `{"pin":"0000"}`, "10.0.0.1"); code != 401 {
			t.Fatalf("try %d: got %d", i, code)
		}
	}
	if code, _, c := do(s, "POST", "/api/login", `{"pin":"4321"}`, "10.0.0.1"); code != 429 || len(c) > 0 {
		t.Fatalf("sixth try: got %d", code)
	}
	if code, _, _ := do(s, "POST", "/api/login", `{"pin":"4321"}`, "10.0.0.2"); code != 200 {
		t.Fatalf("another address: got %d", code)
	}
}

func TestAPIAnswers(t *testing.T) {
	s, h := newServer(t, "")
	h.Camera("cam", "Cam", "test")
	for _, tc := range []struct {
		method, path, body string
		code               int
		want               string
	}{
		{"GET", "/api/recordings", "", 200, "[]"}, // not null: the UI loops over it
		{"GET", "/api/pairings", "", 200, "[]"},
		{"GET", "/api/info", "", 200, `"authed":true`},
		{"GET", "/api/cameras", "", 200, `"id":"cam"`},
		{"POST", "/api/cameras/cam/control", `nonsense`, 400, "error"},
		{"POST", "/api/cameras/cam/control", `{"zoom":2}`, 400, "error"},
		{"POST", "/api/cameras/cam/control", `{"cmd":"set_role","role":"standby"}`, 400, "not allowed"},
		{"POST", "/api/cameras/cam/control", `{"cmd":"keyframe"}`, 502, "remote control"},
		{"POST", "/api/cameras/cam/record", `{"action":"stop","where":"hub"}`, 409, "not recording"},
		{"GET", "/files/cam/none.mp4", "", 404, ""},
		{"GET", "/files/%2e%2e/%2e%2e/etc/passwd", "", 400, "invalid"},
		{"DELETE", "/api/recordings/cam/none.mp4", "", 404, "error"},
		{"GET", "/ws/stream/none", "", 404, ""},
		{"GET", "/ws/stream/cam", "", 400, "websocket"},
		{"GET", "/view/cam", "", 200, "<!doctype html>"},
	} {
		code, body, _ := do(s, tc.method, tc.path, tc.body, "10.0.0.1")
		if code != tc.code || !strings.Contains(body, tc.want) {
			t.Errorf("%s %s %s: %d %.120s", tc.method, tc.path, tc.body, code, body)
		}
	}
}

func TestOtherWebSitesCannotWatch(t *testing.T) {
	for _, tc := range []struct {
		origin, forwarded string
		blocked           bool
	}{
		{"", "", false}, // not a browser
		{"http://hub:7702", "", false},
		{"https://cam.example", "cam.example", false}, // behind a reverse proxy
		{"http://evil.example", "", true},
		{"http://hub:80", "", true},
		{"null", "", true},
	} {
		r := httptest.NewRequest("GET", "http://hub:7702/ws/stream/cam", nil)
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Sec-WebSocket-Key", "x")
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("X-Forwarded-Host", tc.forwarded)
		w := httptest.NewRecorder() // cannot be upgraded, so allowed requests fail later
		upgrade(w, r)
		if (w.Code == http.StatusForbidden) != tc.blocked {
			t.Errorf("Origin %q: status %d", tc.origin, w.Code)
		}
	}
}

// A viewer must get "init" and then a keyframe before anything else, whether it
// joins with a cached picture or in the middle of a stream.
func TestStreamStartsWithInitThenKeyframe(t *testing.T) {
	video := func(key bool, pts int64) *hub.Frame {
		nal := byte(0x41)
		if key {
			nal = 0x65
		}
		return &hub.Frame{Track: wire.TrackVideo, Key: key, PTS: pts, Data: []byte{0, 0, 0, 1, nal, 0x80}}
	}
	for _, cached := range []bool{true, false} {
		t.Run(fmt.Sprintf("cached=%v", cached), func(t *testing.T) {
			s, h := newServer(t, "4321") // watching needs no PIN
			c := h.Camera("cam", "Cam", "test")
			c.SetStreams(wire.Streams{Video: &wire.VideoInfo{Codec: "h264", Width: 640, Height: 360, FPS: 30},
				Audio: &wire.AudioInfo{Codec: "aac", SampleRate: 48000, Channels: 1}})
			c.Publish(&hub.Frame{Track: wire.TrackVideo, Config: true, Data: []byte{0, 0, 0, 1, 0x67, 0x64, 0, 0x28, 0xac, 0, 0, 0, 1, 0x68, 0xee}})
			c.Publish(&hub.Frame{Track: wire.TrackAudio, Config: true, Data: []byte{0x11, 0x88}})
			if cached {
				c.Publish(video(true, 7))
			}
			srv := httptest.NewServer(s.Handler())
			defer srv.Close()
			next := dialWS(t, srv.Listener.Addr().String(), "/ws/stream/cam")
			if op, p := next(); op != opText || !strings.Contains(string(p), `"type":"camera"`) {
				t.Fatalf("first message: %s", p)
			}
			if !cached {
				c.Publish(&hub.Frame{Track: wire.TrackAudio, PTS: 5, Data: []byte{1}})
				c.Publish(video(false, 6))
				c.Publish(video(true, 7))
			}
			c.Publish(video(false, 8))

			op, p := next()
			var init struct {
				Type         string
				Video, Audio struct{ Codec, MP4 string }
			}
			if err := json.Unmarshal(p, &init); op != opText || err != nil || init.Type != "init" {
				t.Fatalf("want init, got %s", p)
			}
			if init.Video.Codec != "avc1.640028" || init.Audio.Codec != "mp4a.40.2" {
				t.Fatalf("codecs: %+v", init)
			}
			for _, b64 := range []string{init.Video.MP4, init.Audio.MP4} {
				if b, err := base64.StdEncoding.DecodeString(b64); err != nil || len(b) < 8 || string(b[4:8]) != "ftyp" {
					t.Fatalf("bad MP4 header %q", b64)
				}
			}
			for i, want := range []struct {
				key byte
				pts uint64
			}{{1, 7}, {0, 8}} {
				op, p := next()
				if op != opBinary || p[0] != wire.TrackVideo || p[1] != want.key || binary.BigEndian.Uint64(p[2:]) != want.pts {
					t.Fatalf("frame %d: op %d, % x", i, op, p)
				}
				if hasSPS := len(p) > 14 && p[14]&0x1f == 7; hasSPS != (want.key == 1) {
					t.Fatalf("frame %d: parameter sets belong in keyframes only: % x", i, p)
				}
			}
		})
	}
}

// dialWS opens a WebSocket and returns a function that reads the next message.
func dialWS(t *testing.T, addr, path string) func() (byte, []byte) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", path)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 101 || resp.Header.Get("Sec-WebSocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("handshake: %v %+v", err, resp)
	}
	return func() (byte, []byte) {
		t.Helper()
		var h [2]byte
		if _, err := io.ReadFull(br, h[:]); err != nil {
			t.Fatal(err)
		}
		n := int(h[1])
		if n == 126 {
			var b [2]byte
			io.ReadFull(br, b[:])
			n = int(binary.BigEndian.Uint16(b[:]))
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(br, p); err != nil {
			t.Fatal(err)
		}
		return h[0] & 0xf, p
	}
}
