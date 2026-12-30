// Package hls serves cameras as HTTP Live Streaming with fragmented MP4, for
// old browsers, TVs and players that know nothing better. It runs a few seconds
// behind. A camera is only packaged while somebody asks for its playlist.
package hls

import (
	"bytes"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ifeelsam/sightline/server/internal/hub"
	"github.com/ifeelsam/sightline/server/internal/mp4"
	"github.com/ifeelsam/sightline/server/internal/record"
	"github.com/ifeelsam/sightline/server/internal/wire"
)

const (
	minSegment = 0.9 // seconds; segments also have to end at a keyframe
	listed     = 5   // segments in the playlist
	kept       = 10  // in memory: players may still fetch ones that just left the playlist
	keptMin    = 3   // even when they are bigger than keptBytes
	keptBytes  = 32 << 20
	firstWait  = 10 * time.Second // for a camera that is just starting
)

type segment struct {
	seq     int64
	epoch   int64 // grows when the video format changes
	seconds float64
	init    []byte
	data    []byte
}

type stream struct {
	mu      sync.Mutex
	segs    []segment
	used    time.Time
	started chan struct{} // closed when the first segment is ready
}

// Server packages cameras on demand.
type Server struct {
	Hub  *hub.Hub
	Idle time.Duration // stop packaging after this long without viewers

	mu      sync.Mutex
	streams map[string]*stream
}

// get returns the camera's stream, starting it if needed.
func (s *Server) get(c *hub.Camera) *stream {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.streams[c.ID]
	if st == nil {
		st = &stream{started: make(chan struct{})}
		if s.streams == nil {
			s.streams = map[string]*stream{}
		}
		s.streams[c.ID] = st
		go s.run(c, st)
	}
	st.used = time.Now()
	return st
}

func (s *Server) idle(id string, st *stream) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(st.used) < s.Idle {
		return false
	}
	delete(s.streams, id)
	return true
}

func (s *Server) run(c *hub.Camera, st *stream) {
	sub := c.Subscribe(256, true)
	defer sub.Close()
	tick := time.NewTicker(s.Idle / 4)
	defer tick.Stop()
	var frag *mp4.Fragmenter
	// Numbers must never go back, also when packaging stops and starts again.
	next := segment{seq: time.Now().Unix(), epoch: time.Now().Unix()}
	gen, hasAudio := -1, false
	for {
		select {
		case <-tick.C:
			if s.idle(c.ID, st) {
				return
			}
		case f := <-sub.C:
			if f.Event != nil || f.Config {
				continue
			}
			if frag == nil || f.Gen != gen {
				info := c.Info()
				if f.Track != wire.TrackVideo || !f.Key || f.Gen != info.Gen {
					continue
				}
				tracks, err := record.Tracks(info)
				if err != nil {
					continue
				}
				init, err := mp4.InitSegment(tracks)
				if err != nil {
					continue
				}
				frag, gen, hasAudio = mp4.NewFragmenter(tracks), f.Gen, len(tracks) > 1
				next = segment{seq: next.seq, epoch: next.epoch + 1, init: init}
			}
			track := 0
			if f.Track == wire.TrackAudio {
				if !hasAudio {
					continue
				}
				track = 1
			}
			cut := frag.Write(track, f.Data, f.PTS, f.Key)
			if cut == nil {
				continue
			}
			next.data = append(next.data, cut.Data...)
			next.seconds += cut.Seconds()
			if next.seconds >= minSegment {
				st.add(next)
				next = segment{seq: next.seq + 1, epoch: next.epoch, init: next.init}
			}
		}
	}
}

func (st *stream) add(seg segment) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.segs) == 0 {
		close(st.started)
	}
	st.segs = append(st.segs, seg)
	size := 0
	for _, x := range st.segs {
		size += len(x.data)
	}
	for len(st.segs) > kept || len(st.segs) > keptMin && size > keptBytes {
		size -= len(st.segs[0].data)
		st.segs[0] = segment{} // free the memory now
		st.segs = st.segs[1:]
	}
}

func (st *stream) playlist() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	segs := st.segs[max(0, len(st.segs)-listed):]
	target := 1.0
	for _, x := range st.segs {
		target = max(target, math.Round(x.seconds))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXT-X-DISCONTINUITY-SEQUENCE:%d\n#EXT-X-INDEPENDENT-SEGMENTS\n",
		int(target), segs[0].seq, segs[0].epoch)
	for i, x := range segs {
		if i > 0 && x.epoch != segs[i-1].epoch {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		if i == 0 || x.epoch != segs[i-1].epoch {
			fmt.Fprintf(&b, "#EXT-X-MAP:URI=\"init-%d.mp4\"\n", x.epoch)
		}
		fmt.Fprintf(&b, "#EXTINF:%.5f,\n%d.m4s\n", x.seconds, x.seq)
	}
	return b.String()
}

func (st *stream) file(name string) []byte {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, x := range st.segs {
		switch name {
		case strconv.FormatInt(x.seq, 10) + ".m4s":
			return x.data
		case fmt.Sprintf("init-%d.mp4", x.epoch):
			return x.init
		}
	}
	return nil
}

// ServeHTTP answers /hls/{id}/{file}.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c, name := s.Hub.Get(r.PathValue("id")), r.PathValue("file")
	if c == nil {
		http.Error(w, "no such camera", http.StatusNotFound)
		return
	}
	if name != "index.m3u8" {
		s.mu.Lock()
		st := s.streams[c.ID]
		s.mu.Unlock()
		var data []byte
		if st != nil {
			data = st.file(name)
		}
		if data == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Cache-Control", "max-age=60")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
		return
	}
	st := s.get(c)
	select {
	case <-st.started:
	case <-r.Context().Done():
		return
	case <-time.After(firstWait):
		http.Error(w, "the camera is not streaming", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write([]byte(st.playlist()))
}
