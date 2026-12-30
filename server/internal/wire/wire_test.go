package wire

import (
	"bytes"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	if err := w.WriteJSON(THello, Hello{Proto: 1, DeviceID: "d", Path: PathWiFi}); err != nil {
		t.Fatal(err)
	}
	m := Media{Track: TrackVideo, Kind: KindFrame, Flags: FlagKey, Seq: 42, PTS: -5, Data: []byte{1, 2, 3}}
	if err := w.Write(TMedia, 0, MediaHeader(m), m.Data); err != nil {
		t.Fatal(err)
	}
	if err := w.Write(TFileChunk, 0, ChunkHeader(7, 1<<40), []byte("abc")); err != nil {
		t.Fatal(err)
	}
	r := NewReader(&buf)
	msg, err := r.Read()
	if err != nil || msg.Type != THello {
		t.Fatal(msg, err)
	}
	msg, _ = r.Read()
	got, err := ParseMedia(msg.Payload)
	if err != nil || got.Seq != 42 || got.PTS != -5 || !got.Key() || !bytes.Equal(got.Data, m.Data) {
		t.Fatalf("%+v %v", got, err)
	}
	msg, _ = r.Read()
	id, off, data, err := ParseChunk(msg.Payload)
	if err != nil || id != 7 || off != 1<<40 || string(data) != "abc" {
		t.Fatal(id, off, data, err)
	}
}

func TestRejectsGarbage(t *testing.T) {
	r := NewReader(bytes.NewReader([]byte{0x55, 0, 0, 0, 0, 0, 0, 0}))
	if _, err := r.Read(); err == nil {
		t.Fatal("unknown type accepted")
	}
	r = NewReader(bytes.NewReader([]byte{TMedia, 0, 0, 0, 0xff, 0xff, 0xff, 0xff}))
	if _, err := r.Read(); err == nil {
		t.Fatal("oversized message accepted")
	}
}
