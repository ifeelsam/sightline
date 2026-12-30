// Package ingest accepts phone-app connections (docs/PROTOCOL.md): one
// device may be connected over several paths at once; the best one carries
// media and the others stand by, ready to take over with no frames lost.
package ingest

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/ifeelsam/sightline/server/internal/hub"
	"github.com/ifeelsam/sightline/server/internal/pin"
	"github.com/ifeelsam/sightline/server/internal/wire"
)

const (
	pingEvery = 500 * time.Millisecond
	deadAfter = 2 * time.Second
)

// Config for the ingest server.
type Config struct {
	HubName string
	HubID   string
	PIN     string // pairing PIN for Wi-Fi cameras
	DataDir string // pairings.json lives here
	// FilesDir receives phone recordings and snapshots (<dir>/<camera>/...).
	FilesDir string
	// OnFile is called after a file arrives completely (may be nil).
	OnFile func(cameraID, kind, path string)
}

type Server struct {
	cfg  Config
	hub  *hub.Hub
	log  *slog.Logger
	mu   sync.Mutex
	devs map[string]*device
	pair *pairings
	pin  *pin.Guard
}

func New(cfg Config, h *hub.Hub, log *slog.Logger) (*Server, error) {
	p, err := loadPairings(filepath.Join(cfg.DataDir, "pairings.json"))
	if err != nil {
		return nil, err
	}
	return &Server{cfg: cfg, hub: h, log: log, devs: map[string]*device{}, pair: p, pin: &pin.Guard{PIN: cfg.PIN}}, nil
}

// Serve accepts camera connections until ln is closed.
func (s *Server) Serve(ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		go s.Handle(conn, "")
	}
}

// Handle runs one connection. forcedPath, when set, overrides the path the
// camera claims (used for AOA, where the hub knows it is USB).
func (s *Server) Handle(conn net.Conn, forcedPath string) {
	defer conn.Close()
	if tc, ok := conn.(*net.TCPConn); ok {
		tc.SetNoDelay(true)
		tc.SetKeepAlive(true)
	}
	r := wire.NewReader(conn)
	w := wire.NewWriter(conn)
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	msg, err := r.Read()
	if err != nil || msg.Type != wire.THello {
		return
	}
	var hello wire.Hello
	if err := json.Unmarshal(msg.Payload, &hello); err != nil || hello.DeviceID == "" || hello.PathID == "" {
		w.WriteJSON(wire.TBye, map[string]string{"reason": "malformed hello"})
		return
	}
	if hello.Proto != 1 {
		w.WriteJSON(wire.TBye, map[string]string{"reason": "unsupported protocol version"})
		return
	}
	if forcedPath != "" {
		hello.Path = forcedPath
	}
	local := isLoopback(conn.RemoteAddr())
	if (hello.Path == wire.PathADB || hello.Path == wire.PathUSBMux) && !local {
		hello.Path = wire.PathWiFi // USB paths always arrive from this machine
	}
	trusted := wire.IsUSB(hello.Path)
	newToken := ""
	if !trusted {
		switch {
		case hello.Token != "" && s.pair.valid(hello.DeviceID, hello.Token):
		case s.cfg.PIN != "" && hello.PIN != "":
			host, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
			if err := s.pin.Check(host, hello.PIN); err != nil {
				w.WriteJSON(wire.TBye, map[string]string{"reason": "pairing required: " + err.Error()})
				s.log.Warn("pairing refused", "name", hello.Name, "from", conn.RemoteAddr(), "err", err)
				return
			}
			newToken = s.pair.issue(hello.DeviceID, hello.Name)
		default:
			w.WriteJSON(wire.TBye, map[string]string{"reason": "pairing required: enter the hub PIN in the app"})
			s.log.Warn("rejected unpaired camera", "name", hello.Name, "from", conn.RemoteAddr())
			return
		}
	} else if hello.Token == "" || !s.pair.valid(hello.DeviceID, hello.Token) {
		// A USB connection pairs the phone for later Wi-Fi use too.
		newToken = s.pair.issue(hello.DeviceID, hello.Name)
	}
	conn.SetReadDeadline(time.Time{})

	d := s.device(hello)
	p := &path{id: hello.PathID, kind: hello.Path, conn: conn, w: w, dev: d, last: time.Now(), ready: make(chan struct{})}
	role, resume := d.attach(p, hello)
	welcome := wire.Welcome{Proto: 1, Hub: s.cfg.HubName, HubID: s.cfg.HubID, CameraID: d.cam.ID, Role: role, ResumeFrom: resume, Token: newToken}
	conn.SetWriteDeadline(time.Now().Add(deadAfter))
	err = w.WriteJSON(wire.TWelcome, welcome)
	close(p.ready)
	if err != nil {
		d.detach(p, err)
		return
	}
	s.log.Info("camera path connected", "camera", d.cam.ID, "name", hello.Name, "path", hello.Path, "role", role, "from", conn.RemoteAddr())
	if role == "primary" {
		d.demoteOthers(p)
	}

	done := make(chan struct{})
	go p.pinger(done)
	err = p.readLoop(r)
	close(done)
	d.detach(p, err)
}

// Shutdown says goodbye to every camera and closes its connections.
func (s *Server) Shutdown() {
	s.closePaths(func(*device, *path) bool { return true }, "hub is stopping")
}

func (s *Server) closePaths(which func(*device, *path) bool, reason string) {
	s.mu.Lock()
	var ps []*path
	for _, d := range s.devs {
		d.mu.Lock()
		for _, p := range d.paths {
			if which(d, p) {
				ps = append(ps, p)
			}
		}
		d.mu.Unlock()
	}
	s.mu.Unlock()
	for _, p := range ps {
		<-p.ready
		p.conn.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
		p.w.WriteJSON(wire.TBye, map[string]string{"reason": reason})
		p.conn.Close()
	}
}

// Pairing describes a paired phone. ID is also its camera id.
type Pairing struct {
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	Paired time.Time `json:"paired"`
}

// Pairings lists the phones that may connect over Wi-Fi, newest first.
func (s *Server) Pairings() []Pairing {
	s.pair.mu.Lock()
	defer s.pair.mu.Unlock()
	out := []Pairing{}
	for dev, p := range s.pair.m {
		out = append(out, Pairing{ID: shortID(dev), Name: p.Name, Paired: p.Paired})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Paired.After(out[j].Paired) })
	return out
}

// Unpair forgets a phone and drops its Wi-Fi connections. It must enter the PIN
// again, or be plugged in over USB. It reports whether the phone was known.
func (s *Server) Unpair(id string) bool {
	if !s.pair.remove(id) {
		return false
	}
	s.closePaths(func(d *device, p *path) bool { return shortID(d.id) == id && !wire.IsUSB(p.kind) }, "pairing required: this phone was removed on the hub")
	s.log.Info("phone unpaired", "camera", id)
	return true
}

func isLoopback(a net.Addr) bool {
	if ta, ok := a.(*net.TCPAddr); ok {
		return ta.IP.IsLoopback()
	}
	return a.Network() != "tcp" // pipes (AOA bridge, tests) are local
}

func (s *Server) device(h wire.Hello) *device {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.devs[h.DeviceID]
	if !ok {
		id := shortID(h.DeviceID)
		d = &device{srv: s, id: h.DeviceID, paths: map[string]*path{}, pending: map[int64]chan json.RawMessage{}, files: map[uint32]*incoming{}}
		d.cam = s.hub.Camera(id, h.Name, h.Platform)
		d.cam.SetController(d)
		s.devs[h.DeviceID] = d
	} else {
		s.hub.Camera(d.cam.ID, h.Name, h.Platform)
	}
	return d
}

func shortID(deviceID string) string {
	sum := sha256.Sum256([]byte(deviceID))
	return hex.EncodeToString(sum[:4])
}

// device is one phone, across all its paths.
type device struct {
	srv *Server
	id  string
	cam *hub.Camera

	mu       sync.Mutex
	paths    map[string]*path
	primary  *path
	session  string
	nextSeq  uint64
	ctrlID   int64
	pending  map[int64]chan json.RawMessage
	files    map[uint32]*incoming
	switches int
}

type path struct {
	id, kind string
	conn     net.Conn
	w        *wire.Writer
	dev      *device
	mu       sync.Mutex
	last     time.Time
	rtt      time.Duration
	ready    chan struct{} // closed once WELCOME, always the first message, is out
}

func (p *path) control(cmd wire.Control) error {
	<-p.ready
	return p.w.WriteJSON(wire.TControl, cmd)
}

func (p *path) touch() {
	p.mu.Lock()
	p.last = time.Now()
	p.mu.Unlock()
}

func (p *path) idle() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Since(p.last)
}

// attach registers a path and decides its role.
func (d *device) attach(p *path, h wire.Hello) (role string, resume uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if h.Session != d.session {
		// A new capture session restarts sequence numbers.
		d.session, d.nextSeq = h.Session, 0
		d.cam.Discontinuity()
	}
	if old, ok := d.paths[p.id]; ok {
		old.conn.Close()
	}
	d.paths[p.id] = p
	if d.primary == nil || wire.PathRank(p.kind) > wire.PathRank(d.primary.kind) {
		d.primary = p
		d.switches++
		d.cam.SetOnline(true, p.kind)
		return "primary", d.nextSeq
	}
	return "standby", d.nextSeq
}

// demoteOthers tells every other path it is now standby, unless a better path
// has taken over in the meantime (it does its own demoting).
func (d *device) demoteOthers(primary *path) {
	d.mu.Lock()
	if d.primary != primary {
		d.mu.Unlock()
		return
	}
	var others []*path
	for _, p := range d.paths {
		if p != primary {
			others = append(others, p)
		}
	}
	d.mu.Unlock()
	for _, p := range others {
		p.control(wire.Control{"id": 0, "cmd": "set_role", "role": "standby"})
	}
}

// detach removes a path and promotes the best standby if it was primary.
func (d *device) detach(p *path, cause error) {
	p.conn.Close()
	d.mu.Lock()
	if d.paths[p.id] != p {
		d.mu.Unlock()
		return
	}
	delete(d.paths, p.id)
	wasPrimary := d.primary == p
	var best *path
	if wasPrimary {
		d.primary = nil
		for _, q := range d.paths {
			if best == nil || wire.PathRank(q.kind) > wire.PathRank(best.kind) {
				best = q
			}
		}
		if best != nil {
			d.primary = best
			d.switches++
		}
	}
	resume := d.nextSeq
	remaining := len(d.paths)
	d.mu.Unlock()

	log := d.srv.log.With("camera", d.cam.ID, "path", p.kind)
	if !wasPrimary {
		log.Info("standby path closed", "remaining", remaining)
		return
	}
	if best == nil {
		log.Warn("camera disconnected", "err", cause)
		d.cam.SetOnline(false, "")
		return
	}
	log.Warn("primary path lost; switching", "to", best.kind, "resume_from", resume, "err", cause)
	if err := best.control(wire.Control{"id": 0, "cmd": "set_role", "role": "primary", "resume_from": resume}); err != nil {
		best.conn.Close()
		return
	}
	d.cam.SetOnline(true, best.kind)
}

func (p *path) pinger(done <-chan struct{}) {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	var nonce uint64
	for {
		select {
		case <-done:
			return
		case <-t.C:
			if p.idle() > deadAfter {
				p.conn.Close()
				return
			}
			nonce++
			b := make([]byte, 16)
			binary.BigEndian.PutUint64(b, nonce)
			binary.BigEndian.PutUint64(b[8:], uint64(time.Now().UnixMicro()))
			p.conn.SetWriteDeadline(time.Now().Add(deadAfter))
			if err := p.w.Write(wire.TPing, 0, b); err != nil {
				p.conn.Close()
				return
			}
		}
	}
}

func (p *path) readLoop(r *wire.Reader) error {
	d := p.dev
	for {
		p.conn.SetReadDeadline(time.Now().Add(deadAfter))
		msg, err := r.Read()
		if err != nil {
			return err
		}
		p.touch()
		switch msg.Type {
		case wire.TMedia:
			m, err := wire.ParseMedia(msg.Payload)
			if err != nil {
				return err
			}
			d.media(m)
		case wire.TPing:
			p.w.Write(wire.TPong, 0, msg.Payload)
		case wire.TPong:
			if len(msg.Payload) >= 16 {
				sent := int64(binary.BigEndian.Uint64(msg.Payload[8:]))
				p.mu.Lock()
				p.rtt = time.Since(time.UnixMicro(sent))
				p.mu.Unlock()
			}
		case wire.TEvent:
			d.event(msg.Payload)
		case wire.TFileOffer:
			d.fileOffer(p, msg.Payload)
		case wire.TFileChunk:
			if err := d.fileChunk(msg.Payload); err != nil {
				d.srv.log.Warn("file transfer", "camera", d.cam.ID, "err", err)
			}
		case wire.TFileDone:
			d.fileDone(p, msg.Payload)
		case wire.TBye:
			return errors.New("camera said bye: " + string(msg.Payload))
		}
	}
}

// media dedupes by sequence number and publishes.
func (d *device) media(m wire.Media) {
	d.mu.Lock()
	if m.Seq < d.nextSeq {
		d.mu.Unlock()
		return // replay overlap after a path switch
	}
	d.nextSeq = m.Seq + 1
	d.mu.Unlock()
	d.cam.Publish(&hub.Frame{
		Track: m.Track, Config: m.Kind == wire.KindConfig, Key: m.Key(), PTS: m.PTS, Data: m.Data,
	})
}

func (d *device) event(p []byte) {
	e, err := wire.ParseEvent(p)
	if err != nil {
		return
	}
	switch e.Type {
	case "streams":
		var s wire.Streams
		if json.Unmarshal(p, &s) == nil {
			d.cam.SetStreams(s)
		}
	case "state":
		var v struct {
			State json.RawMessage `json:"state"`
		}
		if json.Unmarshal(p, &v) == nil && v.State != nil {
			d.cam.SetState(v.State)
		}
	case "caps":
		var v struct {
			Caps json.RawMessage `json:"caps"`
		}
		if json.Unmarshal(p, &v) == nil && v.Caps != nil {
			d.cam.SetCaps(v.Caps)
		}
	case "discontinuity":
		d.cam.Discontinuity()
	case "reply":
		var v struct {
			ID int64 `json:"id"`
		}
		if json.Unmarshal(p, &v) == nil {
			d.mu.Lock()
			ch := d.pending[v.ID]
			delete(d.pending, v.ID)
			d.mu.Unlock()
			if ch != nil {
				ch <- json.RawMessage(p)
			}
		}
	case "log":
		var v struct {
			Level, Msg string
		}
		json.Unmarshal(p, &v)
		d.srv.log.Info("camera: "+v.Msg, "camera", d.cam.ID, "level", v.Level)
	}
}

// Control implements hub.Controller over the best available path.
func (d *device) Control(cmd wire.Control, timeout time.Duration) (json.RawMessage, error) {
	d.mu.Lock()
	target := d.primary
	if target == nil {
		for _, p := range d.paths {
			target = p
			break
		}
	}
	d.ctrlID++
	id := d.ctrlID
	ch := make(chan json.RawMessage, 1)
	d.pending[id] = ch
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.pending, id)
		d.mu.Unlock()
	}()
	if target == nil {
		return nil, errors.New("camera is offline")
	}
	msg := wire.Control{}
	for k, v := range cmd {
		msg[k] = v
	}
	msg["id"] = id
	if err := target.control(msg); err != nil {
		return nil, err
	}
	select {
	case r := <-ch:
		var v struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		json.Unmarshal(r, &v)
		if !v.OK {
			return r, errors.New(nonEmpty(v.Error, "camera refused the command"))
		}
		return r, nil
	case <-time.After(timeout):
		return nil, errors.New("camera did not answer")
	}
}

func nonEmpty(s, f string) string {
	if s == "" {
		return f
	}
	return s
}

// PathInfo is exposed for status pages.
type PathInfo struct {
	Kind    string  `json:"kind"`
	Primary bool    `json:"primary"`
	RTTms   float64 `json:"rtt_ms"`
}

// Paths lists the connected paths of a camera.
func (s *Server) Paths(cameraID string) []PathInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.devs {
		if d.cam.ID != cameraID {
			continue
		}
		d.mu.Lock()
		var out []PathInfo
		for _, p := range d.paths {
			p.mu.Lock()
			out = append(out, PathInfo{Kind: p.kind, Primary: p == d.primary, RTTms: float64(p.rtt.Microseconds()) / 1000})
			p.mu.Unlock()
		}
		d.mu.Unlock()
		return out
	}
	return nil
}

// ---- pairing tokens ----

type pairings struct {
	path string
	mu   sync.Mutex
	m    map[string]pairing
}

type pairing struct {
	TokenHash string    `json:"token_sha256"`
	Name      string    `json:"name"`
	Paired    time.Time `json:"paired"`
	token     string    // only in memory, see issue
}

func loadPairings(path string) (*pairings, error) {
	p := &pairings{path: path, m: map[string]pairing{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &p.m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return p, nil
}

func hashToken(t string) string {
	s := sha256.Sum256([]byte(t))
	return hex.EncodeToString(s[:])
}

func (p *pairings) valid(dev, token string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.m[dev]
	return ok && subtle.ConstantTimeCompare([]byte(e.TokenHash), []byte(hashToken(token))) == 1
}

func (p *pairings) issue(dev, name string) string {
	b := make([]byte, 24)
	rand.Read(b)
	tok := hex.EncodeToString(b)
	p.mu.Lock()
	// USB and Wi-Fi often pair at the same moment. Give both the same token, or
	// the phone may keep the one that the other path has just replaced.
	if e := p.m[dev]; e.token != "" && time.Since(e.Paired) < 30*time.Second {
		p.mu.Unlock()
		return e.token
	}
	p.m[dev] = pairing{TokenHash: hashToken(tok), Name: name, Paired: time.Now(), token: tok}
	p.save()
	p.mu.Unlock()
	return tok
}

func (p *pairings) remove(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for dev := range p.m {
		if shortID(dev) == id {
			delete(p.m, dev)
			p.save()
			return true
		}
	}
	return false
}

// save must be called with p.mu held.
func (p *pairings) save() {
	data, _ := json.MarshalIndent(p.m, "", "  ")
	if err := os.MkdirAll(filepath.Dir(p.path), 0o700); err == nil {
		os.WriteFile(p.path, data, 0o600)
	}
}
