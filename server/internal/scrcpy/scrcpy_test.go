package scrcpy

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestVerifyServer(t *testing.T) {
	if err := VerifyServer(); err != nil {
		t.Fatal(err)
	}
}

func TestRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	w := Writer{&buf}
	must(t, w.Header(CodecH264, true))
	must(t, w.Session(1920, 1080))
	must(t, w.Packet(Packet{Config: true, Data: []byte{0, 0, 0, 1, 0x67, 1}}))
	must(t, w.Packet(Packet{KeyFrame: true, PTS: 33_333, Data: []byte{0, 0, 0, 1, 0x65, 2}}))
	must(t, w.Packet(Packet{PTS: 66_666, Data: []byte{0, 0, 0, 1, 0x41, 3}}))

	d, err := NewDemuxer(&buf, true)
	if err != nil {
		t.Fatal(err)
	}
	if d.CodecName() != "h264" {
		t.Fatalf("codec %s", d.CodecName())
	}
	ev, _ := d.Next()
	if ev.Session == nil || ev.Session.Width != 1920 || ev.Session.Height != 1080 {
		t.Fatalf("session %+v", ev)
	}
	ev, _ = d.Next()
	if !ev.Packet.Config {
		t.Fatal("expected config packet")
	}
	ev, _ = d.Next()
	if !ev.Packet.KeyFrame || ev.Packet.PTS != 33_333 {
		t.Fatalf("key packet %+v", ev.Packet)
	}
	ev, _ = d.Next()
	if ev.Packet.KeyFrame || ev.Packet.PTS != 66_666 || ev.Packet.Data[5] != 3 {
		t.Fatalf("packet %+v", ev.Packet)
	}
	if _, err := d.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF, got %v", err)
	}
}

func TestDisabledStream(t *testing.T) {
	if _, err := NewDemuxer(bytes.NewReader([]byte{0, 0, 0, 0, 1}), true); !errors.Is(err, ErrStreamDisabled) {
		t.Fatalf("got %v", err)
	}
}

func TestStreamCommand(t *testing.T) {
	cmd := StreamCommand(0x1234abcd, CameraOptions{
		Facing: "back", Size: "1920x1080", FPS: 30, Codec: "h264",
		Bitrate: 20_000_000, KeyframeInterval: 1, BitrateMode: "cbr",
	})
	for _, want := range []string{
		"com.genymobile.scrcpy.Server 5.0.1 ", "scid=1234abcd", "video_source=camera",
		"camera_facing=back", "camera_size=1920x1080", "camera_fps=30", "audio=false",
		"video_codec_options=i-frame-interval:int=1,bitrate-mode:int=2",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command lacks %q: %s", want, cmd)
		}
	}
	if SocketName(0x1234abcd) != "scrcpy_1234abcd" {
		t.Fatal(SocketName(0x1234abcd))
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
