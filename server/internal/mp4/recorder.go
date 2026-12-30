package mp4

import (
	"bufio"
	"os"
	"sync/atomic"
	"time"

	"github.com/ifeelsam/sightline/server/internal/h26x"
)

// Recorder writes samples to a fragmented MP4 (path + ".part.mp4") and turns
// it into a faststart MP4 at path on Finish. Memory use is one fragment plus
// ~24 bytes of index per sample.
type Recorder struct {
	path   string
	f      *os.File
	w      *bufio.Writer
	tracks []Track
	seq    uint32
	pos    int64
	refs   []sampleRef

	pending  [][]Sample // samples of the current fragment
	startDTS []uint64   // per track: decode time of pending[0]
	next     []uint64   // per track: decode time after the last written sample
	first    []int64    // per track: first PTS (µs), -1 until seen
	last     []int64    // per track: PTS of the held-back sample
	held     []*heldSample
	base     int64 // recording start, µs
	Started  time.Time
	bytes    atomic.Int64 // read by status requests while recording
}

type heldSample struct {
	data []byte
	pts  int64
	key  bool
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
	r := &Recorder{path: path, f: f, w: bufio.NewWriterSize(f, 1<<20), tracks: tracks, base: -1, Started: time.Now()}
	n := len(tracks)
	r.pending, r.startDTS, r.next = make([][]Sample, n), make([]uint64, n), make([]uint64, n)
	r.first, r.last, r.held = make([]int64, n), make([]int64, n), make([]*heldSample, n)
	for i := range r.first {
		r.first[i] = -1
	}
	if _, err := r.w.Write(init); err != nil {
		f.Close()
		return nil, err
	}
	r.pos = int64(len(init))
	return r, nil
}

func (r *Recorder) toTS(track int, us int64) uint64 {
	if us < 0 {
		us = 0
	}
	return uint64(us) * uint64(r.tracks[track].timescale()) / 1e6
}

// Write adds one frame. Video fragments are cut at keyframes, so the file
// is playable up to the last complete fragment at any moment.
func (r *Recorder) Write(track int, data []byte, pts int64, key bool) error {
	if r.base < 0 {
		if track != 0 || !key {
			return nil // start on a video keyframe
		}
		r.base = pts
	}
	if pts < r.base {
		return nil
	}
	if track == 0 && key && r.held[0] != nil && len(r.pending[0]) > 0 {
		r.flushHeld(0, pts)
		for i := 1; i < len(r.tracks); i++ {
			if r.held[i] != nil {
				r.flushHeld(i, r.held[i].pts+r.audioFrameUS(i))
			}
		}
		if err := r.writeFragment(); err != nil {
			return err
		}
	}
	if r.held[track] != nil {
		r.flushHeld(track, pts)
	}
	if r.first[track] < 0 {
		r.first[track] = pts
		r.startDTS[track] = r.toTS(track, pts-r.base)
		r.next[track] = r.startDTS[track]
	}
	if r.tracks[track].Video {
		data = h26x.ToLengthPrefixed(r.tracks[track].Codec, data)
	}
	r.held[track] = &heldSample{data: data, pts: pts, key: key}
	return nil
}

func (r *Recorder) audioFrameUS(track int) int64 {
	return 1024 * 1e6 / int64(r.tracks[track].SampleRate)
}

// flushHeld moves the held sample into the fragment now that its duration
// (time until the next sample) is known.
func (r *Recorder) flushHeld(track int, nextPTS int64) {
	h := r.held[track]
	r.held[track] = nil
	end := r.toTS(track, nextPTS-r.base)
	start := r.next[track]
	if len(r.pending[track]) == 0 {
		r.startDTS[track] = start
	}
	dur := uint64(1)
	if end > start {
		dur = end - start
	}
	if !r.tracks[track].Video {
		dur = 1024
	}
	r.pending[track] = append(r.pending[track], Sample{Data: h.data, Duration: uint32(dur), Key: h.key || !r.tracks[track].Video})
	r.next[track] = start + dur
}

func (r *Recorder) writeFragment() error {
	empty := true
	for _, p := range r.pending {
		if len(p) > 0 {
			empty = false
		}
	}
	if empty {
		return nil
	}
	r.seq++
	frag := Fragment(r.seq, r.pending, r.startDTS)
	// Record where each sample landed, for the faststart rewrite.
	moofLen := len(frag) - 8
	for _, p := range r.pending {
		for _, s := range p {
			moofLen -= len(s.Data)
		}
	}
	off := r.pos + int64(moofLen) + 8
	for ti, p := range r.pending {
		for _, s := range p {
			r.refs = append(r.refs, sampleRef{track: ti, off: off, size: uint32(len(s.Data)), duration: s.Duration, key: s.Key})
			off += int64(len(s.Data))
		}
		r.pending[ti] = r.pending[ti][:0]
	}
	if _, err := r.w.Write(frag); err != nil {
		return err
	}
	r.pos += int64(len(frag))
	r.bytes.Store(r.pos)
	return r.w.Flush()
}

// Bytes written so far.
func (r *Recorder) Bytes() int64 { return r.bytes.Load() }

// Finish closes the recording and writes the faststart MP4. If the rewrite
// fails, the fragmented .part.mp4 is kept (it plays in most players).
func (r *Recorder) Finish() (string, error) {
	for i := range r.tracks {
		if h := r.held[i]; h != nil {
			var step int64
			if r.tracks[i].Video {
				step = 33_333
			} else {
				step = r.audioFrameUS(i)
			}
			r.flushHeld(i, h.pts+step)
		}
	}
	if err := r.writeFragment(); err != nil {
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
