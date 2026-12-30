// Package hub fans each camera's encoded media out to viewers, recorders and
// servers without ever copying or re-encoding frames.
//
// Memory stays bounded: each camera caches only the frames since its last
// video keyframe (capped by bytes) so new viewers start instantly, and each
// subscriber has a fixed-size queue. A subscriber that falls behind skips to
// the next keyframe instead of growing a backlog.
package hub

import (
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/ifeelsam/sightline/server/internal/wire"
)

// Frame is one encoded unit. It is immutable once published.
type Frame struct {
	Track  byte // wire.TrackVideo or wire.TrackAudio
	Config bool // codec configuration (Annex-B parameter sets / AAC ASC)
	Key    bool
	PTS    int64  // µs, camera clock
	Data   []byte // never modified after publish
	Gen    int    // Info.Gen this frame belongs to; set by Publish
	// Event, when set, is a JSON notification (state change, resync) and the
	// other fields are unused.
	Event []byte
}

// Info describes a camera's current streams.
type Info struct {
	Video       *wire.VideoInfo `json:"video,omitempty"`
	Audio       *wire.AudioInfo `json:"audio,omitempty"`
	VideoConfig []byte          `json:"-"`
	AudioConfig []byte          `json:"-"`
	// Gen changes whenever viewers must reinitialise their decoders.
	Gen int `json:"gen"`
}

// Controller sends commands to a camera and returns its reply.
type Controller interface {
	Control(cmd wire.Control, timeout time.Duration) (json.RawMessage, error)
}

const gopCacheLimit = 24 << 20

// Camera is one video source.
type Camera struct {
	ID       string
	Name     string
	Platform string // android, ios, scrcpy, test

	mu        sync.Mutex
	info      Info
	gop       []*Frame
	gopBytes  int
	caching   bool
	subs      map[*Sub]struct{}
	online    bool
	path      string
	state     json.RawMessage
	caps      json.RawMessage
	ctrl      Controller
	lastFrame time.Time
	stats     counters
}

type counters struct {
	frames, bytes, dropped uint64
	window                 []stamp
}

type stamp struct {
	at    time.Time
	bytes int
	video bool
}

// Sub receives frames from one camera.
type Sub struct {
	C       chan *Frame
	cam     *Camera
	needKey bool
	lossy   bool
	Dropped uint64
}

// ErrNoController means the camera cannot be controlled remotely.
var ErrNoController = errors.New("this camera does not accept remote control")

// Snapshot returns the camera's public description.
type Snapshot struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Platform string          `json:"platform"`
	Online   bool            `json:"online"`
	Path     string          `json:"path,omitempty"`
	Info     Info            `json:"streams"`
	State    json.RawMessage `json:"state,omitempty"`
	Caps     json.RawMessage `json:"caps,omitempty"`
	FPS      float64         `json:"fps"`
	Kbps     float64         `json:"kbps"`
	Viewers  int             `json:"viewers"`
	Dropped  uint64          `json:"dropped_frames"`
	Control  bool            `json:"controllable"`
}

func (c *Camera) Snapshot() Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := Snapshot{
		ID: c.ID, Name: c.Name, Platform: c.Platform, Online: c.online, Path: c.path,
		Info: c.info, State: c.state, Caps: c.caps, Viewers: len(c.subs),
		Dropped: c.stats.dropped, Control: c.ctrl != nil,
	}
	c.trimWindow(time.Now())
	if w := c.stats.window; len(w) > 1 {
		span := w[len(w)-1].at.Sub(w[0].at).Seconds()
		if span > 0 {
			var vf, b int
			for _, x := range w {
				b += x.bytes
				if x.video {
					vf++
				}
			}
			s.FPS = float64(int(float64(vf-1)/span*100)) / 100
			s.Kbps = float64(int(float64(b*8)/span/10)) / 100
		}
	}
	return s
}

func (c *Camera) trimWindow(now time.Time) {
	w := c.stats.window
	i := 0
	for i < len(w) && now.Sub(w[i].at) > 3*time.Second {
		i++
	}
	if i > 0 {
		c.stats.window = append(w[:0], w[i:]...)
	}
}

// Info returns the current stream description.
func (c *Camera) Info() Info {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.info
}

// SetOnline records connectivity and the active path.
func (c *Camera) SetOnline(online bool, path string) {
	c.mu.Lock()
	changed := c.online != online || c.path != path
	c.online, c.path = online, path
	c.mu.Unlock()
	if changed {
		c.notify(map[string]any{"type": "online", "online": online, "path": path})
	}
}

// SetController attaches (or with nil detaches) remote control.
func (c *Camera) SetController(ctrl Controller) {
	c.mu.Lock()
	c.ctrl = ctrl
	c.mu.Unlock()
}

// Control forwards a command to the camera.
func (c *Camera) Control(cmd wire.Control) (json.RawMessage, error) {
	c.mu.Lock()
	ctrl := c.ctrl
	c.mu.Unlock()
	if ctrl == nil {
		return nil, ErrNoController
	}
	return ctrl.Control(cmd, 8*time.Second)
}

// sameDecoder reports whether a decoder set up for a also plays b.
func sameDecoder(a, b wire.Streams) bool {
	if (a.Video == nil) != (b.Video == nil) || (a.Audio == nil) != (b.Audio == nil) {
		return false
	}
	if a.Video != nil && (a.Video.Codec != b.Video.Codec || a.Video.Width != b.Video.Width || a.Video.Height != b.Video.Height) {
		return false
	}
	return a.Audio == nil || a.Audio.Codec == b.Audio.Codec && a.Audio.SampleRate == b.Audio.SampleRate && a.Audio.Channels == b.Audio.Channels
}

// SetStreams updates the stream description (from a "streams" event). Cameras
// repeat it on every path switch, which must not restart viewers or recordings.
func (c *Camera) SetStreams(s wire.Streams) {
	c.mu.Lock()
	same := sameDecoder(wire.Streams{Video: c.info.Video, Audio: c.info.Audio}, s)
	c.info.Video, c.info.Audio = s.Video, s.Audio
	if s.Audio == nil {
		c.info.AudioConfig = nil
	}
	if !same {
		c.info.Gen++
	}
	c.mu.Unlock()
	c.notify(map[string]any{"type": "streams"})
}

// SetState stores the camera's latest state/caps JSON and tells viewers.
func (c *Camera) SetState(state json.RawMessage) {
	c.mu.Lock()
	c.state = state
	c.mu.Unlock()
	c.notifyRaw(append([]byte(`{"type":"state","state":`), append(state, '}')...))
}

func (c *Camera) SetCaps(caps json.RawMessage) {
	c.mu.Lock()
	c.caps = caps
	c.mu.Unlock()
	c.notify(map[string]any{"type": "caps"})
}

// Discontinuity drops cached frames and makes every subscriber wait for the
// next keyframe (used when frames were lost or the encoder restarted).
func (c *Camera) Discontinuity() {
	c.mu.Lock()
	c.gop, c.gopBytes, c.caching = nil, 0, false
	for s := range c.subs {
		s.needKey = true
	}
	c.info.Gen++
	c.mu.Unlock()
	c.notify(map[string]any{"type": "resync"})
}

// Publish distributes a frame. The caller must not modify f afterwards.
func (c *Camera) Publish(f *Frame) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if f.Config {
		changed := false
		if f.Track == wire.TrackVideo {
			changed = string(c.info.VideoConfig) != string(f.Data)
			c.info.VideoConfig = f.Data
		} else {
			changed = string(c.info.AudioConfig) != string(f.Data)
			c.info.AudioConfig = f.Data
		}
		if changed {
			c.info.Gen++
			// Decoders must restart from a keyframe with the new config.
			if f.Track == wire.TrackVideo {
				c.gop, c.gopBytes, c.caching = nil, 0, false
				for s := range c.subs {
					s.needKey = true
				}
			}
		}
	}
	f.Gen = c.info.Gen
	if !f.Config {
		c.lastFrame = now
		c.stats.frames++
		c.stats.bytes += uint64(len(f.Data))
		c.stats.window = append(c.stats.window, stamp{at: now, bytes: len(f.Data), video: f.Track == wire.TrackVideo})
		if len(c.stats.window) > 2048 {
			c.trimWindow(now)
		}
		if f.Track == wire.TrackVideo && f.Key {
			c.gop, c.gopBytes, c.caching = c.gop[:0], 0, true
		}
		if c.caching {
			if c.gopBytes+len(f.Data) <= gopCacheLimit {
				c.gop = append(c.gop, f)
				c.gopBytes += len(f.Data)
			} else {
				c.caching = false
			}
		}
	}
	for s := range c.subs {
		c.deliver(s, f)
	}
}

// deliver must be called with c.mu held.
func (c *Camera) deliver(s *Sub, f *Frame) {
	if s.needKey && !f.Config && f.Event == nil {
		if f.Track != wire.TrackVideo || !f.Key {
			return
		}
		s.needKey = false
	}
	select {
	case s.C <- f:
	default:
		s.Dropped++
		c.stats.dropped++
		if s.lossy {
			s.needKey = true
		}
	}
}

func (c *Camera) notify(v any) {
	b, _ := json.Marshal(v)
	c.notifyRaw(b)
}

func (c *Camera) notifyRaw(b []byte) {
	f := &Frame{Event: b}
	c.mu.Lock()
	defer c.mu.Unlock()
	for s := range c.subs {
		select {
		case s.C <- f:
		default:
		}
	}
}

// Subscribe returns a subscriber primed with the codec configs and the
// cached frames since the last keyframe. queue is the channel size. A lossy
// subscriber skips to the next keyframe when its queue is full; a lossless
// one (recorders) only counts drops.
func (c *Camera) Subscribe(queue int, lossy bool) *Sub {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := &Sub{C: make(chan *Frame, queue+len(c.gop)+2), cam: c, lossy: lossy}
	if c.info.VideoConfig != nil {
		s.C <- &Frame{Track: wire.TrackVideo, Config: true, Data: c.info.VideoConfig}
	}
	if c.info.AudioConfig != nil {
		s.C <- &Frame{Track: wire.TrackAudio, Config: true, Data: c.info.AudioConfig}
	}
	if c.caching && len(c.gop) > 0 {
		for _, f := range c.gop {
			s.C <- f
		}
	} else {
		s.needKey = true
	}
	if c.subs == nil {
		c.subs = map[*Sub]struct{}{}
	}
	c.subs[s] = struct{}{}
	return s
}

// Close detaches the subscriber.
func (s *Sub) Close() {
	s.cam.mu.Lock()
	delete(s.cam.subs, s)
	s.cam.mu.Unlock()
}

// Hub is the registry of cameras.
type Hub struct {
	mu      sync.Mutex
	cams    map[string]*Camera
	order   []string
	changed chan struct{}
}

func New() *Hub { return &Hub{cams: map[string]*Camera{}, changed: make(chan struct{})} }

// Camera returns the camera with id, creating it if needed.
func (h *Hub) Camera(id, name, platform string) *Camera {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c, ok := h.cams[id]; ok {
		if name != "" {
			c.mu.Lock()
			c.Name, c.Platform = name, platform
			c.mu.Unlock()
		}
		return c
	}
	c := &Camera{ID: id, Name: name, Platform: platform}
	h.cams[id] = c
	h.order = append(h.order, id)
	return c
}

// Get finds a camera by id. "default" (or "") picks the first online camera,
// else the first one known.
func (h *Hub) Get(id string) *Camera {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c, ok := h.cams[id]; ok {
		return c
	}
	if id != "" && id != "default" && id != "sightline" {
		return nil
	}
	var first *Camera
	for _, k := range h.order {
		c := h.cams[k]
		if first == nil {
			first = c
		}
		c.mu.Lock()
		on := c.online
		c.mu.Unlock()
		if on {
			return c
		}
	}
	return first
}

// List returns snapshots sorted by id.
func (h *Hub) List() []Snapshot {
	h.mu.Lock()
	cams := make([]*Camera, 0, len(h.cams))
	for _, c := range h.cams {
		cams = append(cams, c)
	}
	h.mu.Unlock()
	out := make([]Snapshot, 0, len(cams))
	for _, c := range cams {
		out = append(out, c.Snapshot())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
