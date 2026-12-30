package mp4

import (
	"bufio"
	"os"
	"sync/atomic"
	"time"

	"github.com/ifeelsam/sightline/server/internal/h26x"
)

// Fragmenter groups samples into MP4 fragments that start at video keyframes.
type Fragmenter struct {
	tracks []Track
	seq    uint32

	pending  [][]Sample // samples of the current fragment
	startDTS []uint64   // per track: decode time of pending[0]
	next     []uint64   // per track: decode time after the last written sample
	first    []int64    // per track: first PTS (µs), -1 until seen
	held     []*heldSample
	base     int64 // start of the first fragment, µs
}

// Cut is a finished fragment. It is valid until the next Write.
type Cut struct {
	Data    []byte // moof+mdat
	Samples [][]Sample
}

type heldSample struct {
	data []byte
	pts  int64
	key  bool
}

// NewFragmenter returns a Fragmenter; tracks[0] must be video.
func NewFragmenter(tracks []Track) *Fragmenter {
	n := len(tracks)
	g := &Fragmenter{tracks: tracks, base: -1, pending: make([][]Sample, n), startDTS: make([]uint64, n),
		next: make([]uint64, n), first: make([]int64, n), held: make([]*heldSample, n)}
	for i := range g.first {
		g.first[i] = -1
	}
	return g
}

func (g *Fragmenter) toTS(track int, us int64) uint64 {
	if us < 0 {
		us = 0
	}
	return uint64(us) * uint64(g.tracks[track].timescale()) / 1e6
}

// Write adds one frame. At a keyframe it returns the fragment before it.
func (g *Fragmenter) Write(track int, data []byte, pts int64, key bool) *Cut {
	if g.base < 0 {
		if track != 0 || !key {
			return nil // start on a video keyframe
		}
		g.base = pts
	}
	if pts < g.base {
		return nil
	}
	var cut *Cut
	if track == 0 && key && g.held[0] != nil && len(g.pending[0]) > 0 {
		g.flushHeld(0, pts)
		for i := 1; i < len(g.tracks); i++ {
			if g.held[i] != nil {
				g.flushHeld(i, g.held[i].pts+g.audioFrameUS(i))
			}
		}
		cut = g.cut()
	}
	if g.held[track] != nil {
		g.flushHeld(track, pts)
	}
	if g.first[track] < 0 {
		g.first[track] = pts
		g.startDTS[track] = g.toTS(track, pts-g.base)
		g.next[track] = g.startDTS[track]
	}
	if g.tracks[track].Video {
		data = h26x.ToLengthPrefixed(g.tracks[track].Codec, data)
	}
	g.held[track] = &heldSample{data: data, pts: pts, key: key}
	return cut
}

// Flush returns what is left, or nil.
func (g *Fragmenter) Flush() *Cut {
	for i, h := range g.held {
		if h != nil {
			step := int64(33_333)
			if !g.tracks[i].Video {
				step = g.audioFrameUS(i)
			}
			g.flushHeld(i, h.pts+step)
		}
	}
	return g.cut()
}

func (g *Fragmenter) audioFrameUS(track int) int64 {
	return 1024 * 1e6 / int64(g.tracks[track].SampleRate)
}

// flushHeld moves the held sample into the fragment now that its duration
// (time until the next sample) is known.
func (g *Fragmenter) flushHeld(track int, nextPTS int64) {
	h := g.held[track]
	g.held[track] = nil
	end := g.toTS(track, nextPTS-g.base)
	start := g.next[track]
	if len(g.pending[track]) == 0 {
		g.startDTS[track] = start
	}
	dur := uint64(1)
	if end > start {
		dur = end - start
	}
	if !g.tracks[track].Video {
		dur = 1024
	}
	g.pending[track] = append(g.pending[track], Sample{Data: h.data, Duration: uint32(dur), Key: h.key || !g.tracks[track].Video})
	g.next[track] = start + dur
}

func (g *Fragmenter) cut() *Cut {
	c := &Cut{Samples: make([][]Sample, len(g.pending))}
	n := 0
	for i, p := range g.pending {
		c.Samples[i] = p
		n += len(p)
		g.pending[i] = p[:0]
	}
	if n == 0 {
		return nil
	}
	g.seq++
	c.Data = Fragment(g.seq, c.Samples, g.startDTS)
	return c
}

// Seconds of video in the fragment.
func (c *Cut) Seconds() float64 {
	n := 0.0
	for _, s := range c.Samples[0] {
		n += float64(s.Duration)
	}
	return n / 90000
}

// Recorder writes samples to a fragmented MP4 (path + ".part.mp4") and turns
// it into a faststart MP4 at path on Finish. Memory use is one fragment plus
// ~24 bytes of index per sample.
type Recorder struct {
	*Fragmenter
	path    string
	f       *os.File
	w       *bufio.Writer
	pos     int64
	refs    []sampleRef
	Started time.Time
	bytes   atomic.Int64 // read by status requests while recording
}

// NewRecorder creates the fragmented file. tracks[0] must be video.
func NewRecorder(path string, tracks []Track) (*Recorder, error) {
	init, err := InitSegment(tracks)
	if err != nil {
		return nil, err
	}
	f, err := os.Create(path + ".part.mp4")
	if err != nil {
		return nil, err
	}
	r := &Recorder{Fragmenter: NewFragmenter(tracks), path: path, f: f, w: bufio.NewWriterSize(f, 1<<20), Started: time.Now()}
	if _, err := r.w.Write(init); err != nil {
		f.Close()
		return nil, err
	}
	r.pos = int64(len(init))
	return r, nil
}

// Write adds one frame. Video fragments are cut at keyframes, so the file
// is playable up to the last complete fragment at any moment.
func (r *Recorder) Write(track int, data []byte, pts int64, key bool) error {
	return r.save(r.Fragmenter.Write(track, data, pts, key))
}

func (r *Recorder) save(c *Cut) error {
	if c == nil {
		return nil
	}
	// Record where each sample landed, for the faststart rewrite.
	off := r.pos + int64(len(c.Data))
	for _, p := range c.Samples {
		for _, s := range p {
			off -= int64(len(s.Data))
		}
	}
	for ti, p := range c.Samples {
		for _, s := range p {
			r.refs = append(r.refs, sampleRef{track: ti, off: off, size: uint32(len(s.Data)), duration: s.Duration, key: s.Key})
			off += int64(len(s.Data))
		}
	}
	if _, err := r.w.Write(c.Data); err != nil {
		return err
	}
	r.pos += int64(len(c.Data))
	r.bytes.Store(r.pos)
	return r.w.Flush()
}

// Bytes written so far.
func (r *Recorder) Bytes() int64 { return r.bytes.Load() }

// Finish closes the recording and writes the faststart MP4. If the rewrite
// fails, the fragmented .part.mp4 is kept (it plays in most players).
func (r *Recorder) Finish() (string, error) {
	if err := r.save(r.Flush()); err != nil {
		r.f.Close()
		return r.f.Name(), err
	}
	if err := r.w.Flush(); err != nil {
		r.f.Close()
		return r.f.Name(), err
	}
	if len(r.refs) == 0 {
		r.f.Close()
		os.Remove(r.f.Name())
		return "", nil
	}
	starts := make([]uint64, len(r.tracks))
	for i := range r.tracks {
		if r.first[i] >= 0 {
			starts[i] = r.toTS(i, r.first[i]-r.base)
		}
	}
	err := faststart(r.f, r.path, r.tracks, r.refs, starts)
	r.f.Close()
	if err != nil {
		return r.f.Name(), err
	}
	os.Remove(r.f.Name())
	return r.path, nil
}
