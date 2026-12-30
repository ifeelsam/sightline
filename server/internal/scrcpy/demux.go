package scrcpy

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Video codec ids sent by the server (four ASCII characters, big endian).
const (
	CodecH264 uint32 = 0x68323634 // "h264"
	CodecH265 uint32 = 0x68323635 // "h265"
	CodecAV1  uint32 = 0x00617631 // "av1"
)

const (
	flagSession  = uint64(1) << 63
	flagConfig   = uint64(1) << 62
	flagKeyFrame = uint64(1) << 61
	ptsMask      = flagKeyFrame - 1

	// maxPacket bounds a single encoded frame; a larger length means the
	// stream is corrupt or not a scrcpy stream at all.
	maxPacket = 64 << 20
)

// ErrStreamDisabled means the server refused to stream (for example because
// the requested camera size is unsupported). Its log explains why.
var ErrStreamDisabled = errors.New("the phone refused to start the camera stream")

// Event is one item from the video socket: either a session change or a
// media packet.
type Event struct {
	Session *Session
	Packet  *Packet
}

// Session is sent at the start of each capture session.
type Session struct {
	Width, Height int
}

// Packet is one MediaCodec output buffer.
type Packet struct {
	Config   bool  // codec configuration (SPS/PPS/VPS), no PTS
	KeyFrame bool  // sync frame
	PTS      int64 // microseconds, monotonically increasing within a session
	Data     []byte
}

// Demuxer reads the scrcpy video socket.
type Demuxer struct {
	r     io.Reader
	Codec uint32
	hdr   [12]byte
}

// NewDemuxer consumes the dummy byte (forward tunnels) and the codec id.
func NewDemuxer(r io.Reader, dummyByte bool) (*Demuxer, error) {
	d := &Demuxer{r: r}
	if dummyByte {
		var b [1]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, fmt.Errorf("read dummy byte: %w", err)
		}
	}
	var id [4]byte
	if _, err := io.ReadFull(r, id[:]); err != nil {
		return nil, fmt.Errorf("read codec id: %w", err)
	}
	d.Codec = binary.BigEndian.Uint32(id[:])
	switch d.Codec {
	case 0, 1:
		return nil, ErrStreamDisabled
	case CodecH264, CodecH265:
		return d, nil
	default:
		return nil, fmt.Errorf("unsupported video codec id %#08x", d.Codec)
	}
}

// Rebind returns a demuxer with the same codec reading from r. The caller
// must not use d afterwards.
func Rebind(d *Demuxer, r io.Reader) *Demuxer {
	return &Demuxer{r: r, Codec: d.Codec}
}

// CodecName returns "h264" or "h265".
func (d *Demuxer) CodecName() string {
	if d.Codec == CodecH265 {
		return "h265"
	}
	return "h264"
}

// Next returns the next event. Packet data is freshly allocated.
func (d *Demuxer) Next() (Event, error) {
	if _, err := io.ReadFull(d.r, d.hdr[:]); err != nil {
		return Event{}, err
	}
	head := binary.BigEndian.Uint64(d.hdr[:8])
	if head&flagSession != 0 {
		w := binary.BigEndian.Uint32(d.hdr[4:8])
		h := binary.BigEndian.Uint32(d.hdr[8:12])
		if w == 0 || h == 0 || w > 16384 || h > 16384 {
			return Event{}, fmt.Errorf("invalid session size %dx%d", w, h)
		}
		return Event{Session: &Session{Width: int(w), Height: int(h)}}, nil
	}
	size := binary.BigEndian.Uint32(d.hdr[8:12])
	if size == 0 || size > maxPacket {
		return Event{}, fmt.Errorf("invalid packet size %d", size)
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(d.r, data); err != nil {
		return Event{}, err
	}
	p := &Packet{Data: data}
	if head&flagConfig != 0 {
		p.Config = true
	} else {
		p.KeyFrame = head&flagKeyFrame != 0
		p.PTS = int64(head & ptsMask)
	}
	return Event{Packet: p}, nil
}

// Writer produces the same wire format; used by tests and the fake phone.
type Writer struct{ W io.Writer }

func (w Writer) Header(codec uint32, dummyByte bool) error {
	var b []byte
	if dummyByte {
		b = append(b, 0)
	}
	b = binary.BigEndian.AppendUint32(b, codec)
	_, err := w.W.Write(b)
	return err
}

func (w Writer) Session(width, height int) error {
	var b [12]byte
	binary.BigEndian.PutUint32(b[0:4], uint32(flagSession>>32))
	binary.BigEndian.PutUint32(b[4:8], uint32(width))
	binary.BigEndian.PutUint32(b[8:12], uint32(height))
	_, err := w.W.Write(b[:])
	return err
}

func (w Writer) Packet(p Packet) error {
	head := uint64(p.PTS) & ptsMask
	if p.Config {
		head = flagConfig
	} else if p.KeyFrame {
		head |= flagKeyFrame
	}
	b := make([]byte, 12, 12+len(p.Data))
	binary.BigEndian.PutUint64(b[0:8], head)
	binary.BigEndian.PutUint32(b[8:12], uint32(len(p.Data)))
	b = append(b, p.Data...)
	_, err := w.W.Write(b)
	return err
}
