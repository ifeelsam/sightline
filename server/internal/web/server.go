// Package web serves the browser UI, the media WebSocket and the JSON API.
package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ifeelsam/sightline/server/internal/h26x"
	"github.com/ifeelsam/sightline/server/internal/hub"
	"github.com/ifeelsam/sightline/server/internal/ingest"
	"github.com/ifeelsam/sightline/server/internal/mp4"
	"github.com/ifeelsam/sightline/server/internal/record"
	"github.com/ifeelsam/sightline/server/internal/wire"
)

//go:embed ui
var uiFS embed.FS

// UI returns the embedded web UI (also copied into the Android app).
func UI() fs.FS {
	sub, _ := fs.Sub(uiFS, "ui")
	return sub
}

type Config struct {
	Name      string
	PIN       string // empty = controls open
	SecretDir string // where the cookie-signing secret is kept
	RTSPPort  int    // for the "use in OBS" hints; 0 = disabled
	Version   string
	Pairings  Pairings // nil hides the paired phones
}

// Pairings manages the phones allowed to connect over Wi-Fi.
type Pairings interface {
	Pairings() []ingest.Pairing
	Unpair(id string) bool
}

// Extra lets main add per-camera details (paths) without import cycles.
type Extra func(cameraID string) map[string]any

type Server struct {
	cfg    Config
	hub    *hub.Hub
	rec    *record.Manager
	log    *slog.Logger
	secret []byte
	extra  Extra

	mu       sync.Mutex
	failures map[string][]time.Time
}

func New(cfg Config, h *hub.Hub, rec *record.Manager, extra Extra, log *slog.Logger) *Server {
	return &Server{cfg: cfg, hub: h, rec: rec, log: log, extra: extra, secret: loadSecret(cfg.SecretDir), failures: map[string][]time.Time{}}
}

func loadSecret(dir string) []byte {
	p := filepath.Join(dir, "cookie-secret")
	if b, err := os.ReadFile(p); err == nil && len(b) == 32 {
		return b
	}
	b := make([]byte, 32)
	rand.Read(b)
	os.MkdirAll(dir, 0o700)
	os.WriteFile(p, b, 0o600)
	return b
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	ui := http.FileServerFS(UI())
	mux.Handle("GET /", s.noCache(ui))
	mux.HandleFunc("GET /view/{id}", s.serveIndex)
	mux.HandleFunc("GET /ws/stream/{id}", s.stream)
	mux.HandleFunc("GET /api/info", s.info)
	mux.HandleFunc("GET /api/cameras", s.cameras)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("POST /api/cameras/{id}/control", s.auth(s.control))
	mux.HandleFunc("POST /api/cameras/{id}/record", s.auth(s.record))
	mux.HandleFunc("POST /api/cameras/{id}/snapshot", s.auth(s.snapshot))
	mux.HandleFunc("GET /api/pairings", s.auth(s.pairings))
	mux.HandleFunc("DELETE /api/pairings/{id}", s.auth(s.unpair))
	mux.HandleFunc("GET /api/recordings", s.recordings)
	mux.HandleFunc("GET /files/{path...}", s.file)
	mux.HandleFunc("DELETE /api/recordings/{path...}", s.auth(s.deleteFile))
	return s.headers(mux)
}

func (s *Server) headers(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		h.ServeHTTP(w, r)
	})
}

func (s *Server) noCache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		h.ServeHTTP(w, r)
	})
}

func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	b, err := fs.ReadFile(UI(), "index.html")
	if err != nil {
		http.Error(w, "missing UI", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(b)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func errJSON(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

// ---- auth ----

const cookieName = "sightline_session"

func (s *Server) sign(exp int64) string {
	m := hmac.New(sha256.New, s.secret)
	fmt.Fprintf(m, "v1|%d", exp)
	return strconv.FormatInt(exp, 10) + "." + hex.EncodeToString(m.Sum(nil))
}

func (s *Server) authed(r *http.Request) bool {
	if s.cfg.PIN == "" {
		return true
	}
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	expStr, _, ok := strings.Cut(c.Value, ".")
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if !ok || err != nil || time.Now().Unix() > exp {
		return false
	}
	return hmac.Equal([]byte(c.Value), []byte(s.sign(exp)))
}

func (s *Server) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			errJSON(w, http.StatusUnauthorized, errors.New("enter the PIN to change settings"))
			return
		}
		h(w, r)
	}
}

func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	s.mu.Lock()
	recent := s.failures[ip][:0]
	for _, t := range s.failures[ip] {
		if time.Since(t) < 5*time.Minute {
			recent = append(recent, t)
		}
	}
	s.failures[ip] = recent
	blocked := len(recent) >= 5
	s.mu.Unlock()
	if blocked {
		errJSON(w, http.StatusTooManyRequests, errors.New("too many wrong PINs; wait a few minutes"))
		return
	}
	var body struct {
		PIN string `json:"pin"`
	}
	json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&body)
	if s.cfg.PIN != "" && subtle.ConstantTimeCompare([]byte(body.PIN), []byte(s.cfg.PIN)) != 1 {
		s.mu.Lock()
		s.failures[ip] = append(s.failures[ip], time.Now())
		s.mu.Unlock()
		errJSON(w, http.StatusUnauthorized, errors.New("wrong PIN"))
		return
	}
	exp := time.Now().Add(30 * 24 * time.Hour).Unix()
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: s.sign(exp), Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Expires: time.Unix(exp, 0)})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---- API ----

func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"name": s.cfg.Name, "version": s.cfg.Version, "authed": s.authed(r),
		"pin_required": s.cfg.PIN != "", "rtsp_port": s.cfg.RTSPPort,
	})
}

func (s *Server) cameras(w http.ResponseWriter, r *http.Request) {
	list := s.hub.List()
	out := make([]map[string]any, 0, len(list))
	for _, c := range list {
		b, _ := json.Marshal(c)
		var m map[string]any
		json.Unmarshal(b, &m)
		m["hub_recording"] = s.rec.Status(c.ID)
		if s.extra != nil {
			for k, v := range s.extra(c.ID) {
				m[k] = v
			}
		}
		out = append(out, m)
	}
	writeJSON(w, 200, out)
}

func (s *Server) camera(w http.ResponseWriter, r *http.Request) *hub.Camera {
	c := s.hub.Get(r.PathValue("id"))
	if c == nil {
		errJSON(w, 404, errors.New("no such camera"))
	}
	return c
}

func (s *Server) control(w http.ResponseWriter, r *http.Request) {
	c := s.camera(w, r)
	if c == nil {
		return
	}
	var cmd wire.Control
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&cmd); err != nil || cmd["cmd"] == nil {
		errJSON(w, 400, errors.New("expected {\"cmd\": ...}"))
		return
	}
	if cmd["cmd"] == "set_role" {
		errJSON(w, 400, errors.New("not allowed"))
		return
	}
	reply, err := c.Control(cmd)
	if err != nil {
		errJSON(w, 502, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(reply)
}

func (s *Server) record(w http.ResponseWriter, r *http.Request) {
	c := s.camera(w, r)
	if c == nil {
		return
	}
	var body struct {
		Action  string `json:"action"`  // start or stop
		Where   string `json:"where"`   // hub, phone or both
		Quality string `json:"quality"` // phone: stream, high, max
	}
	json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
	if body.Where == "" {
		body.Where = "hub"
	}
	var errs []string
	if body.Where == "hub" || body.Where == "both" {
		var err error
		if body.Action == "start" {
			err = s.rec.Start(c)
		} else {
			err = s.rec.Stop(c.ID)
		}
		if err != nil {
			errs = append(errs, "homelab: "+err.Error())
		}
	}
	if body.Where == "phone" || body.Where == "both" {
		cmd := wire.Control{"cmd": "record_stop"}
		if body.Action == "start" {
			cmd = wire.Control{"cmd": "record_start", "quality": nonEmpty(body.Quality, "high"), "upload": true}
		}
		if _, err := c.Control(cmd); err != nil {
			errs = append(errs, "phone: "+err.Error())
		}
	}
	if len(errs) > 0 {
		errJSON(w, 409, errors.New(strings.Join(errs, "; ")))
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "hub": s.rec.Status(c.ID)})
}

func nonEmpty(s, f string) string {
	if s == "" {
		return f
	}
	return s
}

// snapshot asks the phone for a full-resolution photo, or stores an image the
// browser captured from the video (for cameras without that ability).
func (s *Server) snapshot(w http.ResponseWriter, r *http.Request) {
	c := s.camera(w, r)
	if c == nil {
		return
	}
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "image/") {
		data, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
		if err != nil {
			errJSON(w, 400, err)
			return
		}
		ext := ".png"
		if strings.Contains(ct, "jpeg") {
			ext = ".jpg"
		}
		p, err := s.rec.SaveSnapshot(c.ID, data, ext)
		if err != nil {
			errJSON(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]string{"file": filepath.Base(p)})
		return
	}
	if _, err := c.Control(wire.Control{"cmd": "snapshot", "upload": true}); err != nil {
		errJSON(w, 502, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) pairings(w http.ResponseWriter, r *http.Request) {
	list := []ingest.Pairing{}
	if s.cfg.Pairings != nil {
		list = s.cfg.Pairings.Pairings()
	}
	writeJSON(w, 200, list)
}

func (s *Server) unpair(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Pairings == nil || !s.cfg.Pairings.Unpair(r.PathValue("id")) {
		errJSON(w, 404, errors.New("no such phone"))
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) recordings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.rec.List())
}

func (s *Server) file(w http.ResponseWriter, r *http.Request) {
	p, err := s.rec.Resolve(r.PathValue("path"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", "attachment; filename=\""+filepath.Base(p)+"\"")
	}
	http.ServeFile(w, r, p)
}

func (s *Server) deleteFile(w http.ResponseWriter, r *http.Request) {
	if err := s.rec.Delete(r.PathValue("path")); err != nil {
		errJSON(w, 404, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---- media stream ----

// stream sends a camera's encoded frames to a browser. Messages:
//
//	text   {"type":"init", video:{codec,width,height,fps,mp4}, audio:{codec,sample_rate,channels,config,mp4}}
//	text   {"type":"state"|"online"|"resync"|"stats", ...}
//	binary [u8 track][u8 flags: 1=key][i64 pts µs][data]
//
// Playback mode (live or delayed) is decided by the browser.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	c := s.hub.Get(r.PathValue("id"))
	if c == nil {
		http.NotFound(w, r)
		return
	}
	ws, err := upgrade(w, r)
	if err != nil {
		return
	}
	defer ws.close()
	sub := c.Subscribe(256, true)
	defer sub.Close()
	gone := make(chan struct{})
	go func() { ws.readLoop(); close(gone) }()

	snap := c.Snapshot()
	hello, _ := json.Marshal(map[string]any{"type": "camera", "camera": snap})
	if ws.write(opText, hello) != nil {
		return
	}
	var (
		params   h26x.ParamSets
		asc      []byte
		inited   bool
		sentGen  = -1
		hasAudio bool
		hdr      [10]byte
	)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-gone:
			return
		case <-tick.C:
			sn := c.Snapshot()
			st, _ := json.Marshal(map[string]any{"type": "stats", "fps": sn.FPS, "kbps": sn.Kbps, "online": sn.Online,
				"path": sn.Path, "viewers": sn.Viewers, "recording": s.rec.Status(c.ID)})
			if ws.write(opText, st) != nil {
				return
			}
		case f := <-sub.C:
			if f.Event != nil {
				if ws.write(opText, f.Event) != nil {
					return
				}
				continue
			}
			info := c.Info()
			if f.Config {
				if f.Track == wire.TrackVideo && info.Video != nil {
					params = h26x.ParamSets{}
					params.Extract(info.Video.Codec, h26x.SplitAnnexB(f.Data))
				} else {
					asc = f.Data
				}
				continue
			}
			if info.Video == nil {
				continue
			}
			if !inited || info.Gen != sentGen {
				if f.Track != wire.TrackVideo || !f.Key || !params.Complete(info.Video.Codec) {
					continue
				}
				codecStr, err := h26x.CodecString(info.Video.Codec, params)
				if err != nil {
					continue
				}
				init := map[string]any{"type": "init", "video": map[string]any{
					"codec": codecStr, "width": info.Video.Width, "height": info.Video.Height, "fps": info.Video.FPS,
					"mp4": mp4Header(mp4.Track{Video: true, Codec: info.Video.Codec, Width: info.Video.Width, Height: info.Video.Height, Params: params}),
				}}
				hasAudio = info.Audio != nil && len(asc) >= 2
				if hasAudio {
					init["audio"] = map[string]any{"codec": h26x.AudioCodecString(asc), "sample_rate": info.Audio.SampleRate,
						"channels": info.Audio.Channels, "config": base64.StdEncoding.EncodeToString(asc),
						"mp4": mp4Header(mp4.Track{Codec: "aac", ASC: asc, SampleRate: info.Audio.SampleRate, Channels: info.Audio.Channels})}
				}
				b, _ := json.Marshal(init)
				if ws.write(opText, b) != nil {
					return
				}
				inited, sentGen = true, info.Gen
			}
			data := f.Data
			if f.Track == wire.TrackAudio && !hasAudio {
				continue
			}
			if f.Track == wire.TrackVideo && f.Key {
				// WebCodecs (Annex-B mode) needs parameter sets in-band.
				data = annexB(h26x.PrependParams(info.Video.Codec, params, h26x.SplitAnnexB(f.Data)))
			}
			hdr[0] = f.Track
			hdr[1] = 0
			if f.Key {
				hdr[1] = 1
			}
			binary.BigEndian.PutUint64(hdr[2:], uint64(f.PTS))
			if ws.write(opBinary, hdr[:], data) != nil {
				return
			}
		}
	}
}

// mp4Header is the base64 MP4 header of one track, for browsers without WebCodecs.
func mp4Header(t mp4.Track) string {
	b, _ := mp4.InitSegment([]mp4.Track{t}) // cannot fail: the parameter sets are complete
	return base64.StdEncoding.EncodeToString(b)
}

func annexB(nalus [][]byte) []byte {
	n := 0
	for _, x := range nalus {
		n += 4 + len(x)
	}
	out := make([]byte, 0, n)
	for _, x := range nalus {
		out = append(out, 0, 0, 0, 1)
		out = append(out, x...)
	}
	return out
}
