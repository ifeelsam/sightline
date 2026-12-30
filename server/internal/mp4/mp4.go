// Package mp4 writes recordings. While recording it writes fragmented MP4
// (playable even if the process dies), and on Finish it rewrites the file as a
// regular "faststart" MP4 (index first), which upload sites such as YouTube
// and X handle best. Samples are copied, never re-encoded.
package mp4

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/ifeelsam/sightline/server/internal/h26x"
)

// Track describes one stream of the recording.
type Track struct {
	Video      bool
	Codec      string // h264, h265, aac
	Width      int
	Height     int
	Params     h26x.ParamSets // video
	ASC        []byte         // audio AudioSpecificConfig
	SampleRate int
	Channels   int
}

func (t Track) timescale() uint32 {
	if t.Video {
		return 90000
	}
	return uint32(t.SampleRate)
}

// ---- box builder ----

type bw struct{ b []byte }

func (w *bw) u8(v byte)    { w.b = append(w.b, v) }
func (w *bw) u16(v uint16) { w.b = binary.BigEndian.AppendUint16(w.b, v) }
func (w *bw) u32(v uint32) { w.b = binary.BigEndian.AppendUint32(w.b, v) }
func (w *bw) u64(v uint64) { w.b = binary.BigEndian.AppendUint64(w.b, v) }
func (w *bw) raw(p []byte) { w.b = append(w.b, p...) }
func (w *bw) zero(n int)   { w.b = append(w.b, make([]byte, n)...) }
func (w *bw) str(s string) { w.b = append(w.b, s...) }
func (w *bw) start(t string) int {
	at := len(w.b)
	w.u32(0)
	w.str(t)
	return at
}
func (w *bw) full(t string, ver byte, flags uint32) int {
	at := w.start(t)
	w.u32(uint32(ver)<<24 | flags)
	return at
}
func (w *bw) end(at int) { binary.BigEndian.PutUint32(w.b[at:], uint32(len(w.b)-at)) }

var matrix = []uint32{0x10000, 0, 0, 0, 0x10000, 0, 0, 0, 0x40000000}

func ftyp(w *bw) {
	at := w.start("ftyp")
	w.str("isom")
	w.u32(0x200)
	w.str("isomiso2iso6avc1mp41")
	w.end(at)
}

func mvhd(w *bw, duration uint64, nextID uint32) {
	at := w.full("mvhd", 1, 0)
	w.u64(0)
	w.u64(0)
	w.u32(1000)
	w.u64(duration)
	w.u32(0x10000)
	w.u16(0x100)
	w.zero(10)
	for _, m := range matrix {
		w.u32(m)
	}
	w.zero(24)
	w.u32(nextID)
	w.end(at)
}

func sampleEntry(w *bw, t Track) error {
	if !t.Video {
		at := w.start("mp4a")
		w.zero(6)
		w.u16(1)
		w.zero(8)
		w.u16(uint16(t.Channels))
		w.u16(16)
		w.zero(4)
		w.u32(uint32(t.SampleRate) << 16)
		esds(w, t)
		w.end(at)
		return nil
	}
	name := "avc1"
	if t.Codec == "h265" {
		name = "hvc1"
	}
	at := w.start(name)
	w.zero(6)
	w.u16(1)
	w.zero(16)
	w.u16(uint16(t.Width))
	w.u16(uint16(t.Height))
	w.u32(0x480000)
	w.u32(0x480000)
	w.u32(0)
	w.u16(1)
	w.zero(32)
	w.u16(0x18)
	w.u16(0xffff)
	if t.Codec == "h265" {
		rec, err := h26x.HVCC(t.Params)
		if err != nil {
			return err
		}
		c := w.start("hvcC")
		w.raw(rec)
		w.end(c)
	} else {
		if len(t.Params.SPS) < 4 || t.Params.PPS == nil {
			return errors.New("missing H.264 parameter sets")
		}
		c := w.start("avcC")
		w.raw(h26x.AVCC(t.Params))
		w.end(c)
	}
	w.end(at)
	return nil
}

func esds(w *bw, t Track) {
	at := w.full("esds", 0, 0)
	desc := func(tag byte, body []byte) []byte {
		return append([]byte{tag, 0x80, 0x80, 0x80, byte(len(body))}, body...)
	}
	dsi := desc(0x05, t.ASC)
	dcd := []byte{0x40, 0x15, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	dcd = desc(0x04, append(dcd, dsi...))
	sl := desc(0x06, []byte{2})
	es := desc(0x03, append(append([]byte{0, 2, 0}, dcd...), sl...))
	w.raw(es)
	w.end(at)
}

// sample tables for a progressive file (empty for fragmented init).
type tables struct {
	durations []uint32
	sizes     []uint32
	offsets   []uint64
	keys      []uint32 // 1-based sample numbers
	ctsStart  uint64   // edit-list delay in movie timescale (ms)
	duration  uint64   // media timescale
}

func trak(w *bw, id uint32, t Track, tb *tables) error {
	at := w.start("trak")
	th := w.full("tkhd", 1, 3)
	w.u64(0)
	w.u64(0)
	w.u32(id)
	w.u32(0)
	var dur uint64
	if tb != nil {
		dur = tb.duration * 1000 / uint64(t.timescale())
	}
	w.u64(dur + tbDelay(tb))
	w.zero(8)
	w.u16(0)
	w.u16(0)
	if t.Video {
		w.u16(0)
	} else {
		w.u16(0x100)
	}
	w.u16(0)
	for _, m := range matrix {
		w.u32(m)
	}
	if t.Video {
		w.u32(uint32(t.Width) << 16)
		w.u32(uint32(t.Height) << 16)
	} else {
		w.u64(0)
	}
	w.end(th)
	if tb != nil && tb.ctsStart > 0 {
		ed := w.start("edts")
		el := w.full("elst", 1, 0)
		w.u32(2)
		w.u64(tb.ctsStart)
		w.u64(0xffffffffffffffff) // empty edit
		w.u32(0x10000)
		w.u64(dur)
		w.u64(0)
		w.u32(0x10000)
		w.end(el)
		w.end(ed)
	}
	md := w.start("mdia")
	mh := w.full("mdhd", 1, 0)
	w.u64(0)
	w.u64(0)
	w.u32(t.timescale())
	if tb != nil {
		w.u64(tb.duration)
	} else {
		w.u64(0)
	}
	w.u16(0x55c4) // "und"
	w.u16(0)
	w.end(mh)
	hd := w.full("hdlr", 0, 0)
	w.u32(0)
	if t.Video {
		w.str("vide")
	} else {
		w.str("soun")
	}
	w.zero(12)
	w.str("sightline\x00")
	w.end(hd)
	mi := w.start("minf")
	if t.Video {
		v := w.full("vmhd", 0, 1)
		w.zero(8)
		w.end(v)
	} else {
		s := w.full("smhd", 0, 0)
		w.zero(4)
		w.end(s)
	}
	di := w.start("dinf")
	dr := w.full("dref", 0, 0)
	w.u32(1)
	u := w.full("url ", 0, 1)
	w.end(u)
	w.end(dr)
	w.end(di)
	st := w.start("stbl")
	sd := w.full("stsd", 0, 0)
	w.u32(1)
	if err := sampleEntry(w, t); err != nil {
		return err
	}
	w.end(sd)
	writeTables(w, t, tb)
	w.end(st)
	w.end(mi)
	w.end(md)
	w.end(at)
	return nil
}

func tbDelay(tb *tables) uint64 {
	if tb == nil {
		return 0
	}
	return tb.ctsStart
}

func writeTables(w *bw, t Track, tb *tables) {
	if tb == nil {
		tb = &tables{}
	}
	// stts: run-length durations
	a := w.full("stts", 0, 0)
	cntAt := len(w.b)
	w.u32(0)
	runs := uint32(0)
	for i := 0; i < len(tb.durations); {
		j := i
		for j < len(tb.durations) && tb.durations[j] == tb.durations[i] {
			j++
		}
		w.u32(uint32(j - i))
		w.u32(tb.durations[i])
		runs++
		i = j
	}
	binary.BigEndian.PutUint32(w.b[cntAt:], runs)
	w.end(a)
	if t.Video && len(tb.sizes) > 0 {
		s := w.full("stss", 0, 0)
		w.u32(uint32(len(tb.keys)))
		for _, k := range tb.keys {
			w.u32(k)
		}
		w.end(s)
	}
	c := w.full("stsc", 0, 0)
	if len(tb.sizes) > 0 {
		w.u32(1)
		w.u32(1)
		w.u32(1)
		w.u32(1)
	} else {
		w.u32(0)
	}
	w.end(c)
	z := w.full("stsz", 0, 0)
	w.u32(0)
	w.u32(uint32(len(tb.sizes)))
	for _, s := range tb.sizes {
		w.u32(s)
	}
	w.end(z)
	o := w.full("co64", 0, 0)
	w.u32(uint32(len(tb.offsets)))
	for _, off := range tb.offsets {
		w.u64(off)
	}
	w.end(o)
}

// InitSegment returns ftyp+moov for fragmented MP4 (also used for HLS).
func InitSegment(tracks []Track) ([]byte, error) {
	w := &bw{}
	ftyp(w)
	mv := w.start("moov")
	mvhd(w, 0, uint32(len(tracks)+1))
	for i, t := range tracks {
		if err := trak(w, uint32(i+1), t, nil); err != nil {
			return nil, err
		}
	}
	mx := w.start("mvex")
	for i := range tracks {
		tr := w.full("trex", 0, 0)
		w.u32(uint32(i + 1))
		w.u32(1)
		w.u32(0)
		w.u32(0)
		w.u32(0)
		w.end(tr)
	}
	w.end(mx)
	w.end(mv)
	return w.b, nil
}

// Sample is one frame in a fragment.
type Sample struct {
	Data     []byte
	Duration uint32 // track timescale
	Key      bool
}

// Fragment returns moof+mdat for samples of several tracks.
// decodeTimes[i] is the start time of track i's first sample.
func Fragment(seq uint32, samples [][]Sample, decodeTimes []uint64) []byte {
	w := &bw{}
	mf := w.start("moof")
	h := w.full("mfhd", 0, 0)
	w.u32(seq)
	w.end(h)
	var offsetFields []int
	for ti, ss := range samples {
		if len(ss) == 0 {
			continue
		}
		tf := w.start("traf")
		th := w.full("tfhd", 0, 0x020000) // default-base-is-moof
		w.u32(uint32(ti + 1))
		w.end(th)
		td := w.full("tfdt", 1, 0)
		w.u64(decodeTimes[ti])
		w.end(td)
		tr := w.full("trun", 0, 0x000001|0x000100|0x000200|0x000400)
		w.u32(uint32(len(ss)))
		offsetFields = append(offsetFields, len(w.b))
		w.u32(0)
		for _, s := range ss {
			w.u32(s.Duration)
			w.u32(uint32(len(s.Data)))
			if s.Key {
				w.u32(0x02000000)
			} else {
				w.u32(0x01010000)
			}
		}
		w.end(tr)
		w.end(tf)
	}
	w.end(mf)
	moofLen := len(w.b)
	md := w.start("mdat")
	pos := moofLen + 8
	k := 0
	for _, ss := range samples {
		if len(ss) == 0 {
			continue
		}
		binary.BigEndian.PutUint32(w.b[offsetFields[k]:], uint32(pos))
		k++
		for _, s := range ss {
			w.raw(s.Data)
			pos += len(s.Data)
		}
	}
	w.end(md)
	return w.b
}

// ---- progressive (faststart) rewrite ----

type sampleRef struct {
	track    int
	off      int64 // in the fragmented file
	size     uint32
	duration uint32
	key      bool
}

// Faststart converts a fragmented file written by Recorder into a regular
// MP4 with the index first. refs are in file order; starts[i] is track i's
// first decode time in its own timescale relative to the recording start.
func faststart(src *os.File, dst string, tracks []Track, refs []sampleRef, starts []uint64) error {
	tbs := make([]*tables, len(tracks))
	for i := range tbs {
		tbs[i] = &tables{ctsStart: starts[i] * 1000 / uint64(tracks[i].timescale())}
	}
	for _, r := range refs {
		tb := tbs[r.track]
		tb.durations = append(tb.durations, r.duration)
		tb.sizes = append(tb.sizes, r.size)
		tb.offsets = append(tb.offsets, 0)
		tb.duration += uint64(r.duration)
		if r.key {
			tb.keys = append(tb.keys, uint32(len(tb.sizes)))
		}
	}
	build := func() ([]byte, error) {
		w := &bw{}
		ftyp(w)
		mv := w.start("moov")
		var longest uint64
		for i, t := range tracks {
			d := tbs[i].duration*1000/uint64(t.timescale()) + tbs[i].ctsStart
			longest = max(longest, d)
		}
		mvhd(w, longest, uint32(len(tracks)+1))
		for i, t := range tracks {
			if err := trak(w, uint32(i+1), t, tbs[i]); err != nil {
				return nil, err
			}
		}
		w.end(mv)
		return w.b, nil
	}
	head, err := build() // sizes are final; offsets are placeholders
	if err != nil {
		return err
	}
	var total uint64
	for _, r := range refs {
		total += uint64(r.size)
	}
	pos := uint64(len(head)) + 16 // 64-bit mdat header
	idx := make([]int, len(tracks))
	for _, r := range refs {
		tbs[r.track].offsets[idx[r.track]] = pos
		idx[r.track]++
		pos += uint64(r.size)
	}
	head, err = build()
	if err != nil {
		return err
	}
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	bwr := bufio.NewWriterSize(out, 1<<20)
	bwr.Write(head)
	var mh [16]byte
	binary.BigEndian.PutUint32(mh[0:], 1)
	copy(mh[4:], "mdat")
	binary.BigEndian.PutUint64(mh[8:], total+16)
	bwr.Write(mh[:])
	buf := make([]byte, 0, 1<<20)
	for _, r := range refs {
		if cap(buf) < int(r.size) {
			buf = make([]byte, r.size)
		}
		b := buf[:r.size]
		if _, err := src.ReadAt(b, r.off); err != nil {
			out.Close()
			os.Remove(tmp)
			return fmt.Errorf("read sample: %w", err)
		}
		bwr.Write(b)
	}
	if err := bwr.Flush(); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

var _ = io.EOF
