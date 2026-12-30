// Package relay is app-free mode: it streams a phone camera over ADB (USB or
// Wi-Fi) using the embedded scrcpy server, switching transports and
// recovering from failures by itself.
package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ifeelsam/sightline/server/internal/adb"
	"github.com/ifeelsam/sightline/server/internal/config"
	"github.com/ifeelsam/sightline/server/internal/hub"
	"github.com/ifeelsam/sightline/server/internal/wire"
)

var errFailback = errors.New("USB is back; switching from Wi-Fi to USB")
var errPaused = errors.New("the Sightline app is connected; app-free mode paused")
var errRestart = errors.New("restarting with new camera settings")

// Relay runs app-free mode: it streams a phone camera through ADB and the
// embedded scrcpy server into a hub camera.
type Relay struct {
	cfg config.Config // used by the running session; Control only changes next
	adb adb.Client
	log *slog.Logger
	cam *hub.Camera

	// Pause, when it returns true, keeps app-free mode idle (used while the
	// Sightline app is streaming, so the two never fight over the camera).
	Pause func() bool
	// DebugSource replaces the phone with a raw scrcpy-format TCP stream.
	DebugSource string

	mu       sync.Mutex
	next     config.Config // settings for the next session
	hwCache  map[string]string
	lastHW   string
	lastAddr string
	restart  context.CancelCauseFunc
	caps     map[string]json.RawMessage // per hardware serial
}

func New(cfg config.Config, cam *hub.Camera, log *slog.Logger) *Relay {
	r := &Relay{cfg: cfg, next: cfg, adb: adb.Client{Binary: cfg.ADB.Binary}, log: log, cam: cam,
		hwCache: map[string]string{}, caps: map[string]json.RawMessage{}}
	cam.SetController(r)
	return r
}

// Run streams until ctx is cancelled, retrying with backoff on any failure.
func (r *Relay) Run(ctx context.Context) error {
	backoff := r.cfg.Relay.MinBackoff
	for ctx.Err() == nil {
		if r.Pause != nil && r.Pause() {
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
			continue
		}
		started := time.Now()
		err := r.session(ctx)
		r.cam.SetOnline(false, "")
		if ctx.Err() != nil {
			return nil
		}
		switch {
		case errors.Is(err, errFailback), errors.Is(err, errRestart):
			r.log.Info(err.Error())
			backoff = r.cfg.Relay.MinBackoff
			continue
		case errors.Is(err, errPaused):
			r.log.Info(err.Error())
			continue
		}
		if time.Since(started) > time.Minute {
			backoff = r.cfg.Relay.MinBackoff
		}
		wait := backoff
		if errors.Is(err, errNoPhone) {
			r.log.Debug("app-free mode: waiting for phone", "reason", err)
			wait = min(backoff, 3*time.Second)
		} else if err != nil {
			r.log.Warn("app-free camera session ended", "err", err, "retry_in", backoff)
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		backoff = min(backoff*2, r.cfg.Relay.MaxBackoff)
	}
	return nil
}

func (r *Relay) session(ctx context.Context) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	r.mu.Lock()
	r.restart = cancel
	r.cfg = r.next
	r.mu.Unlock()

	var s *stream
	var err error
	transport := "scrcpy"
	if r.DebugSource != "" {
		s, err = r.openTCP(ctx, r.DebugSource)
	} else {
		var c candidate
		if c, err = r.selectDevice(ctx); err != nil {
			return err
		}
		if c.Transport == adb.Wireless {
			transport = "wifi"
		}
		r.log.Info("app-free mode: starting camera", "transport", c.Transport, "device", c.HWSerial, "model", c.Model,
			"size", r.cfg.Camera.Size, "fps", r.cfg.Camera.FPS, "codec", r.cfg.Camera.Codec)
		r.loadCaps(ctx, c)
		s, err = r.openADB(ctx, c)
		if err == nil {
			r.rememberSuccess(c)
			if c.Transport == adb.Wireless && r.cfg.Device.Mode == config.ModeAuto && r.cfg.Device.Failback {
				go r.watchFailback(ctx, cancel, c.HWSerial)
			}
		}
	}
	if err != nil {
		return err
	}
	defer s.close()
	go func() { <-ctx.Done(); s.close() }()
	if r.Pause != nil {
		go func() {
			t := time.NewTicker(2 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if r.Pause() {
						cancel(errPaused)
						return
					}
				}
			}
		}()
	}
	r.publishState(r.cfg)
	err = r.pump(ctx, s, transport)
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	return s.detail(err)
}

// pump forwards frames from the phone into the hub camera.
func (r *Relay) pump(ctx context.Context, s *stream, transport string) error {
	codec := s.dmx.CodecName()
	wantW, wantH := parseSize(r.cfg.Camera.Size)
	bitrate := r.cfg.Camera.BitrateWired
	if transport == "wifi" {
		bitrate = r.cfg.Camera.BitrateWireless
	}
	r.cam.Discontinuity()
	online := false
	for {
		ev, err := s.dmx.Next()
		if err != nil {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			if strings.Contains(err.Error(), "i/o timeout") {
				return fmt.Errorf("no frames from the phone for %s", r.cfg.Relay.StallTimeout)
			}
			return fmt.Errorf("camera stream: %w", err)
		}
		if ev.Session != nil {
			w, h := ev.Session.Width, ev.Session.Height
			if w != wantW || h != wantH {
				r.log.Warn("phone is sending a different resolution than configured", "got", fmt.Sprintf("%dx%d", w, h), "configured", r.cfg.Camera.Size)
			}
			r.cam.SetStreams(wire.Streams{Video: &wire.VideoInfo{Codec: codec, Width: w, Height: h, FPS: r.cfg.Camera.FPS, Bitrate: bitrate}})
			continue
		}
		p := ev.Packet
		f := &hub.Frame{Track: wire.TrackVideo, Config: p.Config, Key: p.KeyFrame, PTS: p.PTS, Data: p.Data}
		if p.Config {
			// Keep only parameter sets in the config.
			f.Data = p.Data
		}
		r.cam.Publish(f)
		if !online && !p.Config {
			online = true
			r.cam.SetOnline(true, transport)
			r.log.Info("app-free mode: streaming", "camera", r.cam.ID, "transport", transport)
		}
	}
}

// loadCaps asks the phone for its cameras once per phone.
func (r *Relay) loadCaps(ctx context.Context, c candidate) {
	r.mu.Lock()
	caps, ok := r.caps[c.HWSerial]
	r.mu.Unlock()
	if !ok {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		list, err := ListCameras(cctx, r.adb, c.ADBSerial, true)
		cancel()
		if err != nil {
			r.log.Debug("could not list cameras", "err", err)
			return
		}
		caps = parseCaps(list)
		r.mu.Lock()
		r.caps[c.HWSerial] = caps
		r.mu.Unlock()
	}
	r.cam.SetCaps(caps)
}

func (r *Relay) publishState(cfg config.Config) {
	c := cfg.Camera
	id := c.ID
	if id == "" {
		id = c.Facing
	}
	st, _ := json.Marshal(map[string]any{"camera_id": id, "size": c.Size, "fps": c.FPS, "codec": c.Codec, "bitrate": c.BitrateWired})
	r.cam.SetState(st)
}

// Control implements hub.Controller: settings changes restart the session.
func (r *Relay) Control(cmd wire.Control, _ time.Duration) (json.RawMessage, error) {
	switch cmd["cmd"] {
	case "keyframe":
		return json.RawMessage(`{"ok":true}`), nil
	case "set":
	default:
		return nil, errors.New("app-free mode cannot do that; install the Sightline app for full control")
	}
	r.mu.Lock()
	next := r.next
	r.mu.Unlock()
	for k, v := range cmd {
		switch k {
		case "camera_id":
			s := fmt.Sprint(v)
			if s == "back" || s == "front" || s == "external" {
				next.Camera.ID, next.Camera.Facing = "", s
			} else {
				next.Camera.ID = s
			}
		case "size":
			next.Camera.Size = fmt.Sprint(v)
		case "fps":
			if f, ok := v.(float64); ok {
				next.Camera.FPS = int(f)
			}
		case "codec":
			next.Camera.Codec = fmt.Sprint(v)
		case "bitrate":
			if f, ok := v.(float64); ok {
				next.Camera.BitrateWired, next.Camera.BitrateWireless = int(f), int(f)
			}
		case "cmd", "id":
		default:
			return nil, fmt.Errorf("app-free mode cannot change %s", k)
		}
	}
	if err := next.Validate(); err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.next = next
	restart := r.restart
	r.mu.Unlock()
	if restart != nil {
		restart(errRestart)
	}
	r.publishState(next)
	return json.RawMessage(`{"ok":true}`), nil
}

func parseSize(s string) (int, int) {
	var w, h int
	fmt.Sscanf(s, "%dx%d", &w, &h)
	return w, h
}

// candidate is one ready adb connection to a phone.
type candidate struct {
	ADBSerial, HWSerial, Transport, Model string
}

var errNoPhone = errors.New("no phone available")

// candidates lists ready phones, with their hardware serials.
func (r *Relay) candidates(ctx context.Context) ([]candidate, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	devs, err := r.adb.Devices(ctx)
	if err != nil {
		return nil, err
	}
	var out []candidate
	for _, d := range devs {
		if !d.Ready() || d.Transport() == adb.Other {
			if d.State == "unauthorized" || d.State == "no permissions" {
				r.log.Debug("phone not usable", "serial", d.Serial, "state", d.State)
			}
			continue
		}
		r.mu.Lock()
		hw, ok := r.hwCache[d.Serial]
		r.mu.Unlock()
		if !ok {
			hw, err = r.adb.HardwareSerial(ctx, d.Serial)
			if err != nil {
				continue
			}
			r.mu.Lock()
			r.hwCache[d.Serial] = hw
			r.mu.Unlock()
		}
		out = append(out, candidate{ADBSerial: d.Serial, HWSerial: hw, Transport: d.Transport(), Model: d.Model})
	}
	return out, nil
}

// selectDevice picks the phone and transport for the next session,
// reconnecting wireless debugging if that is the only way left.
func (r *Relay) selectDevice(ctx context.Context) (candidate, error) {
	cands, err := r.candidates(ctx)
	if err != nil {
		return candidate{}, err
	}
	c, err := pick(cands, r.cfg.Device)
	if err == nil {
		return c, nil
	}
	if r.cfg.Device.Mode == config.ModeUSB || !errors.Is(err, errNoPhone) {
		return candidate{}, err
	}
	if r.reconnectWireless(ctx) {
		if cands, err2 := r.candidates(ctx); err2 == nil {
			if c, err2 := pick(cands, r.cfg.Device); err2 == nil {
				return c, nil
			}
		}
	}
	return candidate{}, err
}

// pick applies the device id and transport mode to the candidates.
func pick(cands []candidate, d config.Device) (candidate, error) {
	if d.ID != "auto" {
		var mine []candidate
		for _, c := range cands {
			if c.HWSerial == d.ID || c.ADBSerial == d.ID {
				mine = append(mine, c)
			}
		}
		cands = mine
	} else {
		phones := map[string]bool{}
		for _, c := range cands {
			phones[c.HWSerial] = true
		}
		if len(phones) > 1 {
			ids := make([]string, 0, len(phones))
			for id := range phones {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			return candidate{}, fmt.Errorf("%d phones are connected; set device.id to one of: %s", len(ids), strings.Join(ids, ", "))
		}
	}
	var usb, wifi []candidate
	for _, c := range cands {
		if c.Transport == adb.USB {
			usb = append(usb, c)
		} else {
			wifi = append(wifi, c)
		}
	}
	sort.Slice(wifi, func(i, j int) bool { return wifi[i].ADBSerial < wifi[j].ADBSerial })
	switch d.Mode {
	case config.ModeUSB:
		if len(usb) > 0 {
			return usb[0], nil
		}
	case config.ModeWireless:
		if len(wifi) > 0 {
			return wifi[0], nil
		}
	default:
		if len(usb) > 0 {
			return usb[0], nil
		}
		if len(wifi) > 0 {
			return wifi[0], nil
		}
	}
	return candidate{}, fmt.Errorf("%w (mode %s): plug the phone in or enable wireless debugging", errNoPhone, d.Mode)
}

// reconnectWireless tries the fixed address, the last working address and
// mDNS-advertised endpoints for the phone. It reports whether it connected.
func (r *Relay) reconnectWireless(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	r.mu.Lock()
	addrs := []string{}
	if r.cfg.Device.WirelessAddress != "" {
		addrs = append(addrs, r.cfg.Device.WirelessAddress)
	}
	if r.lastAddr != "" && r.lastAddr != r.cfg.Device.WirelessAddress {
		addrs = append(addrs, r.lastAddr)
	}
	want := r.cfg.Device.ID
	if want == "auto" {
		want = r.lastHW
	}
	r.mu.Unlock()

	if r.cfg.Device.MDNS {
		if svcs, err := r.adb.MDNSServices(ctx); err == nil {
			var matches []string
			for _, s := range svcs {
				if want == "" || s.HardwareSerial() == want {
					matches = append(matches, s.Address)
				}
			}
			// With no known phone, only guess when exactly one is advertised.
			if want != "" || len(matches) == 1 {
				addrs = append(matches, addrs...)
			}
		}
	}
	for _, a := range addrs {
		if err := r.adb.Connect(ctx, a); err == nil {
			r.log.Info("reconnected wireless debugging", "address", a)
			return true
		} else {
			r.log.Debug("wireless connect failed", "address", a, "err", err)
		}
	}
	return false
}

func (r *Relay) rememberSuccess(c candidate) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastHW = c.HWSerial
	if c.Transport == adb.Wireless && strings.Contains(c.ADBSerial, ":") && !strings.Contains(c.ADBSerial, "._adb-tls") {
		r.lastAddr = c.ADBSerial
	}
}

// watchFailback ends a wireless session once the same phone is on USB again.
func (r *Relay) watchFailback(ctx context.Context, cancel context.CancelCauseFunc, hw string) {
	t := time.NewTicker(r.cfg.Relay.FailbackCheck)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cands, err := r.candidates(ctx)
			if err != nil {
				continue
			}
			for _, c := range cands {
				if c.HWSerial == hw && c.Transport == adb.USB {
					cancel(errFailback)
					return
				}
			}
		}
	}
}
