// Package wire implements the Sightline Wire Protocol (docs/PROTOCOL.md).
package wire

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// Message types.
const (
	THello      byte = 0x01
	TWelcome    byte = 0x02
	TControl    byte = 0x03
	TEvent      byte = 0x04
	TMedia      byte = 0x10
	TPing       byte = 0x20
	TPong       byte = 0x21
	TFileOffer  byte = 0x30
	TFileAccept byte = 0x31
	TFileChunk  byte = 0x32
	TFileDone   byte = 0x33
	TFileAck    byte = 0x34
	TBye        byte = 0x7f
)

// MaxPayload bounds a single message.
const MaxPayload = 32 << 20

const headerLen = 8

// Media tracks and kinds.
const (
	TrackVideo = 0
	TrackAudio = 1
	KindConfig = 0
	KindFrame  = 1
	FlagKey    = 1 << 0
	FlagEOS    = 1 << 1
)

const mediaHeaderLen = 20

func known(t byte) bool {
	switch t {
	case THello, TWelcome, TControl, TEvent, TMedia, TPing, TPong,
		TFileOffer, TFileAccept, TFileChunk, TFileDone, TFileAck, TBye:
		return true
	}
	return false
}

// Msg is one framed message. Payload is owned by the receiver.
type Msg struct {
	Type    byte
	Flags   byte
	Payload []byte
}

// Reader reads framed messages.
type Reader struct {
	r   *bufio.Reader
	hdr [headerLen]byte
}

func NewReader(r io.Reader) *Reader { return &Reader{r: bufio.NewReaderSize(r, 64<<10)} }

func (r *Reader) Read() (Msg, error) {
	if _, err := io.ReadFull(r.r, r.hdr[:]); err != nil {
		return Msg{}, err
	}
	t := r.hdr[0]
	if !known(t) {
		return Msg{}, fmt.Errorf("unknown message type %#x", t)
	}
	n := binary.BigEndian.Uint32(r.hdr[4:])
	if n > MaxPayload {
		return Msg{}, fmt.Errorf("message too large (%d bytes)", n)
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r.r, p); err != nil {
		return Msg{}, err
	}
	return Msg{Type: t, Flags: r.hdr[1], Payload: p}, nil
}

// Writer writes framed messages; safe for concurrent use.
type Writer struct {
	mu sync.Mutex
	w  *bufio.Writer
}

func NewWriter(w io.Writer) *Writer { return &Writer{w: bufio.NewWriterSize(w, 64<<10)} }

// Write sends one message and flushes.
func (w *Writer) Write(t byte, flags byte, parts ...[]byte) error {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	if n > MaxPayload {
		return errors.New("payload too large")
	}
	var h [headerLen]byte
	h[0], h[1] = t, flags
	binary.BigEndian.PutUint32(h[4:], uint32(n))
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := w.w.Write(h[:]); err != nil {
		return err
	}
	for _, p := range parts {
		if _, err := w.w.Write(p); err != nil {
			return err
		}
	}
	return w.w.Flush()
}

// WriteJSON sends a JSON message.
func (w *Writer) WriteJSON(t byte, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return w.Write(t, 0, b)
}

// Media is a decoded MEDIA message. Data aliases the message payload.
type Media struct {
	Track, Kind, Flags byte
	Seq                uint64
	PTS                int64 // µs
	Data               []byte
}

func (m Media) Key() bool { return m.Flags&FlagKey != 0 }

func ParseMedia(p []byte) (Media, error) {
	if len(p) < mediaHeaderLen {
		return Media{}, errors.New("short media message")
	}
	m := Media{
		Track: p[0], Kind: p[1], Flags: p[2],
		Seq:  binary.BigEndian.Uint64(p[4:]),
		PTS:  int64(binary.BigEndian.Uint64(p[12:])),
		Data: p[mediaHeaderLen:],
	}
	if m.Track > TrackAudio || m.Kind > KindFrame {
		return Media{}, fmt.Errorf("bad media track/kind %d/%d", m.Track, m.Kind)
	}
	return m, nil
}

// MediaHeader encodes the media sub-header (used with Writer.Write parts).
func MediaHeader(m Media) []byte {
	b := make([]byte, mediaHeaderLen)
	b[0], b[1], b[2] = m.Track, m.Kind, m.Flags
	binary.BigEndian.PutUint64(b[4:], m.Seq)
	binary.BigEndian.PutUint64(b[12:], uint64(m.PTS))
	return b
}

// ParseChunk decodes FILE_CHUNK.
func ParseChunk(p []byte) (id uint32, off uint64, data []byte, err error) {
	if len(p) < 12 {
		return 0, 0, nil, errors.New("short file chunk")
	}
	return binary.BigEndian.Uint32(p), binary.BigEndian.Uint64(p[4:]), p[12:], nil
}

func ChunkHeader(id uint32, off uint64) []byte {
	b := make([]byte, 12)
	binary.BigEndian.PutUint32(b, id)
	binary.BigEndian.PutUint64(b[4:], off)
	return b
}

// Hello is sent by the camera first.
type Hello struct {
	Proto      int    `json:"proto"`
	DeviceID   string `json:"device_id"`
	Name       string `json:"name"`
	Platform   string `json:"platform"`
	AppVersion string `json:"app_version"`
	Session    string `json:"session"`
	Path       string `json:"path"`
	PathID     string `json:"path_id"`
	Token      string `json:"token,omitempty"`
	PIN        string `json:"pin,omitempty"`
	LastSeq    uint64 `json:"last_seq"`
}

// Welcome is the hub's answer.
type Welcome struct {
	Proto      int    `json:"proto"`
	Hub        string `json:"hub"`
	HubID      string `json:"hub_id"`
	CameraID   string `json:"camera_id"`
	Role       string `json:"role"`
	ResumeFrom uint64 `json:"resume_from"`
	Token      string `json:"token,omitempty"`
}

// Path names and their preference (higher is better).
const (
	PathAOA    = "usb-aoa"
	PathADB    = "usb-adb"
	PathUSBMux = "usbmux"
	PathWiFi   = "wifi"
)

func PathRank(p string) int {
	switch p {
	case PathAOA:
		return 3
	case PathADB, PathUSBMux:
		return 2
	case PathWiFi:
		return 1
	}
	return 0
}

// IsUSB reports whether a path is a physical connection.
func IsUSB(p string) bool { return p == PathAOA || p == PathADB || p == PathUSBMux }

// Control is a hub → camera command. Args are merged into the object.
type Control map[string]any

// Event is a camera → hub event; Type selects the schema.
type Event struct {
	Type string          `json:"type"`
	Raw  json.RawMessage `json:"-"`
}

func ParseEvent(p []byte) (Event, error) {
	var e Event
	if err := json.Unmarshal(p, &e); err != nil {
		return e, err
	}
	e.Raw = p
	return e, nil
}

// Streams describes the media tracks.
type Streams struct {
	Video *VideoInfo `json:"video"`
	Audio *AudioInfo `json:"audio"`
}

type VideoInfo struct {
	Codec   string `json:"codec"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	FPS     int    `json:"fps"`
	Bitrate int    `json:"bitrate"`
}

type AudioInfo struct {
	Codec      string `json:"codec"`
	SampleRate int    `json:"sample_rate"`
	Channels   int    `json:"channels"`
	Bitrate    int    `json:"bitrate"`
}

// FileOffer starts a file transfer.
type FileOffer struct {
	FileID uint32 `json:"file_id"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type FileAccept struct {
	FileID uint32 `json:"file_id"`
	Offset int64  `json:"offset"`
	Skip   bool   `json:"skip,omitempty"`
}

type FileAck struct {
	FileID uint32 `json:"file_id"`
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
}
