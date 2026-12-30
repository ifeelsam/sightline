// Package camclient is a reference implementation of the camera side of the
// Sightline Wire Protocol. It is what the Android and iOS apps implement, and
// it drives the fake camera used in tests.
package camclient

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/ifeelsam/sightline/server/internal/wire"
)

// Dialer opens one path to the hub.
type Dialer struct {
	Path string // wire.PathADB, wire.PathWiFi, ...
	Dial func(ctx context.Context) (net.Conn, error)
}

type Config struct {
	DeviceID, Name, Platform string
	PIN                      string // for first Wi-Fi pairing
	BufferBytes              int    // resume buffer, default 8 MiB
	// OnControl handles commands other than set_role; returns ok/error.
	OnControl func(cmd wire.Control) error
	Log       *slog.Logger
}

type entry struct {
	m    wire.Media
	size int
}

type Client struct {
	cfg     Config
	session string

	mu      sync.Mutex
	seq     uint64
	buf     []entry
	bufSize int
	configs [2]*wire.Media
	streams []byte
	state   []byte
	caps    []byte
	primary *cpath
	paths   map[*cpath]struct{}
	token   string

	Switches int // number of times a path became primary
}

type cpath struct {
	kind string
	id   string
	conn net.Conn
	w    *wire.Writer

	primary bool   // the hub's last word on this path
	resume  uint64 // resume_from that came with it
}

func New(cfg Config) *Client {
	if cfg.BufferBytes == 0 {
		cfg.BufferBytes = 8 << 20
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Client{cfg: cfg, session: randHex(8), paths: map[*cpath]struct{}{}}
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// SetStreams records the stream description and sends it to the primary.
func (c *Client) SetStreams(s wire.Streams) {
	b, _ := json.Marshal(struct {
		Type string `json:"type"`
		wire.Streams
	}{"streams", s})
	c.mu.Lock()
	c.streams = b
	p := c.primary
	c.mu.Unlock()
	if p != nil {
		p.w.Write(wire.TEvent, 0, b)
	}
}

// SetState publishes camera state to every path.
func (c *Client) SetState(state any) {
	b, _ := json.Marshal(map[string]any{"type": "state", "state": state})
	c.mu.Lock()
	c.state = b
	var ps []*cpath
	for p := range c.paths {
		ps = append(ps, p)
	}
	c.mu.Unlock()
	for _, p := range ps {
		p.w.Write(wire.TEvent, 0, b)
	}
}

// SetCaps publishes what the camera can do to every path.
func (c *Client) SetCaps(caps any) {
	b, _ := json.Marshal(map[string]any{"type": "caps", "caps": caps})
	c.mu.Lock()
	c.caps = b
	var ps []*cpath
	for p := range c.paths {
		ps = append(ps, p)
	}
	c.mu.Unlock()
	for _, p := range ps {
		p.w.Write(wire.TEvent, 0, b)
	}
}

// Publish assigns a sequence number, buffers and sends a media unit.
func (c *Client) Publish(track, kind, flags byte, pts int64, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := wire.Media{Track: track, Kind: kind, Flags: flags, Seq: c.seq, PTS: pts, Data: data}
	c.seq++
	if kind == wire.KindConfig {
		mm := m
		c.configs[track] = &mm
	} else {
		if track == wire.TrackVideo && m.Key() {
			c.trim()
		}
		if len(c.buf) > 0 || (track == wire.TrackVideo && m.Key()) {
			c.buf = append(c.buf, entry{m: m, size: len(data)})
			c.bufSize += len(data)
		}
	}
	if c.primary != nil {
		if err := c.primary.send(m); err != nil {
			c.primary.conn.Close()
		}
	}
}

// trim drops whole GOPs from the front while over budget (keeps the latest).
func (c *Client) trim() {
	for c.bufSize > c.cfg.BufferBytes {
		next := -1
		for i := 1; i < len(c.buf); i++ {
			if c.buf[i].m.Track == wire.TrackVideo && c.buf[i].m.Key() {
				next = i
				break
			}
		}
		if next < 0 {
			return
		}
		for _, e := range c.buf[:next] {
			c.bufSize -= e.size
		}
		c.buf = append(c.buf[:0], c.buf[next:]...)
	}
}

func (p *cpath) send(m wire.Media) error {
	p.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	return p.w.Write(wire.TMedia, 0, wire.MediaHeader(m), m.Data)
}

// becomePrimary replays from resume (called with c.mu held).
func (c *Client) becomePrimary(p *cpath, resume uint64) error {
	c.primary = p
	p.primary, p.resume = true, resume
	c.Switches++
	if c.streams != nil {
		if err := p.w.Write(wire.TEvent, 0, c.streams); err != nil {
			return err
		}
	}
	start := -1
	for i, e := range c.buf {
		if e.m.Seq >= resume {
			start = i
			break
		}
	}
	gap := len(c.buf) == 0 || c.buf[0].m.Seq > resume || start < 0
	if gap && resume != 0 && resume < c.seq {
		// What the hub needs is gone: resync from the newest keyframe.
		p.w.WriteJSON(wire.TEvent, map[string]string{"type": "discontinuity"})
		start = -1
		for i := len(c.buf) - 1; i >= 0; i-- {
			if c.buf[i].m.Track == wire.TrackVideo && c.buf[i].m.Key() {
				start = i
				break
			}
		}
	}
	for _, cfg := range c.configs {
		if cfg != nil {
			if err := p.send(*cfg); err != nil {
				return err
			}
		}
	}
	if start >= 0 {
		for _, e := range c.buf[start:] {
			if err := p.send(e.m); err != nil {
				return err
			}
		}
	}
	return nil
}

// release stops using p (called with c.mu held). Paths are read independently,
// so "Wi-Fi is primary" can arrive after the hub already chose USB. The hub will
// not promote USB again, so go back to it here; the hub drops duplicate frames.
func (c *Client) release(p *cpath) {
	p.primary = false
	if c.primary != p {
		return
	}
	c.primary = nil
	for q := range c.paths {
		if q.primary {
			if err := c.becomePrimary(q, q.resume); err != nil {
				q.conn.Close()
			}
			return
		}
	}
}

// Run keeps every path connected until ctx ends.
func (c *Client) Run(ctx context.Context, dialers []Dialer) {
	var wg sync.WaitGroup
	for _, d := range dialers {
		wg.Add(1)
		go func(d Dialer) {
			defer wg.Done()
			for ctx.Err() == nil {
				err := c.runPath(ctx, d)
				if ctx.Err() != nil {
					return
				}
				c.cfg.Log.Debug("path ended", "path", d.Path, "err", err)
				select {
				case <-ctx.Done():
				case <-time.After(500 * time.Millisecond):
				}
			}
		}(d)
	}
	wg.Wait()
}

func (c *Client) runPath(ctx context.Context, d Dialer) error {
	conn, err := d.Dial(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	p := &cpath{kind: d.Path, id: randHex(6), conn: conn, w: wire.NewWriter(conn)}
	r := wire.NewReader(conn)

	c.mu.Lock()
	hello := wire.Hello{Proto: 1, DeviceID: c.cfg.DeviceID, Name: c.cfg.Name, Platform: c.cfg.Platform,
		AppVersion: "ref", Session: c.session, Path: d.Path, PathID: p.id, Token: c.token, LastSeq: c.seq}
	if c.token == "" {
		hello.PIN = c.cfg.PIN
	}
	c.mu.Unlock()
	if err := p.w.WriteJSON(wire.THello, hello); err != nil {
		return err
	}
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	msg, err := r.Read()
	if err != nil {
		return err
	}
	if msg.Type == wire.TBye {
		return errors.New("hub refused: " + string(msg.Payload))
	}
	var wel wire.Welcome
	if msg.Type != wire.TWelcome || json.Unmarshal(msg.Payload, &wel) != nil {
		return errors.New("bad welcome")
	}
	c.mu.Lock()
	if wel.Token != "" {
		c.token = wel.Token
	}
	c.paths[p] = struct{}{}
	if c.caps != nil {
		p.w.Write(wire.TEvent, 0, c.caps)
	}
	if c.state != nil {
		p.w.Write(wire.TEvent, 0, c.state)
	}
	if wel.Role == "primary" {
		err = c.becomePrimary(p, wel.ResumeFrom)
	}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.paths, p)
		c.release(p)
		c.mu.Unlock()
	}()
	if err != nil {
		return err
	}

	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(500 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				b := make([]byte, 16)
				binary.BigEndian.PutUint64(b[8:], uint64(time.Now().UnixMicro()))
				conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
				if p.w.Write(wire.TPing, 0, b) != nil {
					conn.Close()
					return
				}
			}
		}
	}()
	for {
		conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		msg, err := r.Read()
		if err != nil {
			return err
		}
		switch msg.Type {
		case wire.TPing:
			p.w.Write(wire.TPong, 0, msg.Payload)
		case wire.TControl:
			var cmd wire.Control
			if json.Unmarshal(msg.Payload, &cmd) != nil {
				continue
			}
			c.control(p, cmd)
		case wire.TBye:
			return errors.New("hub said bye")
		}
	}
}

func (c *Client) control(p *cpath, cmd wire.Control) {
	id, _ := cmd["id"].(float64)
	if cmd["cmd"] == "set_role" {
		c.mu.Lock()
		if cmd["role"] == "primary" {
			r, _ := cmd["resume_from"].(float64)
			if err := c.becomePrimary(p, uint64(r)); err != nil {
				p.conn.Close()
			}
		} else {
			c.release(p)
		}
		c.mu.Unlock()
		return
	}
	reply := map[string]any{"type": "reply", "id": id, "ok": true}
	if c.cfg.OnControl != nil {
		if err := c.cfg.OnControl(cmd); err != nil {
			reply["ok"], reply["error"] = false, err.Error()
		}
	} else {
		reply["ok"], reply["error"] = false, "not supported"
	}
	p.w.WriteJSON(wire.TEvent, reply)
}

// Primary returns the active path kind ("" if none).
func (c *Client) Primary() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.primary == nil {
		return ""
	}
	return c.primary.kind
}
