package record

import (
	"bytes"
	"encoding/binary"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ifeelsam/sightline/server/internal/hub"
	"github.com/ifeelsam/sightline/server/internal/wire"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func params(level byte) []byte {
	return []byte{0, 0, 0, 1, 0x67, 0x64, 0, level, 0xac, 0, 0, 0, 1, 0x68, 0xee, 0x3c}
}

// feed publishes a config and one second of video starting with a keyframe.
func feed(c *hub.Camera, level byte, from int64) {
	c.Publish(&hub.Frame{Track: wire.TrackVideo, Config: true, Data: params(level)})
	for i := range int64(30) {
		nal := byte(0x41)
		if i == 0 {
			nal = 0x65
		}
		c.Publish(&hub.Frame{Track: wire.TrackVideo, Key: i == 0, PTS: (from + i) * 33_333, Data: []byte{0, 0, 0, 1, nal, 0x80, 1, 2}})
	}
}

func camera() *hub.Camera {
	c := hub.New().Camera("cam", "Cam", "test")
	c.SetStreams(wire.Streams{Video: &wire.VideoInfo{Codec: "h264", Width: 640, Height: 360, FPS: 30}})
	return c
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 400 {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for ", what)
}

func write(t *testing.T, dir, name string, size int, age time.Duration) string {
	t.Helper()
	p := filepath.Join(dir, "cam", name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	os.Chtimes(p, when, when)
	return p
}

func names(m *Manager) string {
	var out []string
	for _, f := range m.List() {
		out = append(out, f.Name)
	}
	return strings.Join(out, " ")
}

func TestCodecChangeStartsANewFile(t *testing.T) {
	m := NewManager(t.TempDir(), 0, quiet)
	c := camera()
	if err := m.Start(c); err != nil {
		t.Fatal(err)
	}
	if m.Start(c) == nil {
		t.Fatal("started twice")
	}
	feed(c, 0x28, 0)
	waitFor(t, "first file", func() bool { return m.Status("cam").File != "" })
	feed(c, 0x33, 30)
	waitFor(t, "second file", func() bool { return strings.Contains(m.Status("cam").File, "_part2") })
	if err := m.Stop("cam"); err != nil {
		t.Fatal(err)
	}
	files := m.List()
	if len(files) != 2 {
		t.Fatalf("want 2 files, got %q", names(m))
	}
	for _, f := range files {
		level := byte(0x28)
		if strings.Contains(f.Name, "_part2") {
			level = 0x33
		}
		p, _ := m.Resolve(f.Path)
		b, _ := os.ReadFile(p)
		if i := bytes.Index(b, []byte("stsz")); i < 0 || binary.BigEndian.Uint32(b[i+12:]) != 30 {
			t.Errorf("%s does not have all 30 frames", f.Name)
		}
		if !bytes.Contains(b, []byte{'a', 'v', 'c', 'C', 1, 0x64, 0, level}) {
			t.Errorf("%s does not have the codec settings it was recorded with", f.Name)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(m.Dir, "cam", "*.part.mp4")); len(left) > 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

func TestStopFromSeveralPlacesAtOnce(t *testing.T) {
	m := NewManager(t.TempDir(), 0, quiet)
	c := camera()
	for range 50 {
		if err := m.Start(c); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() { defer wg.Done(); m.Stop("cam") }() // must not panic
		}
		wg.Wait()
		if m.Status("cam").Recording {
			t.Fatal("still recording")
		}
	}
	if m.Stop("cam") == nil {
		t.Fatal("stopping when idle should say so")
	}
}

func TestInterruptedRecordingsAreRecovered(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a_hub.mp4.part.mp4", 500, 0)
	write(t, dir, "b_hub.mp4.part.mp4", 0, 0) // died before anything was written
	write(t, dir, "phone.mp4.part", 100, 0)   // an upload that will resume
	m := NewManager(dir, 0, quiet)
	if got := names(m); got != "a_hub_recovered.mp4" {
		t.Fatalf("got %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "cam", "phone.mp4.part")); err != nil {
		t.Fatal("touched an unfinished upload")
	}
}

func TestQuotaDeletesOldestAndKeepsNewest(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, 250, quiet)
	write(t, dir, "old.mp4", 100, 3*time.Hour)
	write(t, dir, "mid.mp4", 100, 2*time.Hour)
	write(t, dir, "new.mp4", 100, time.Hour)
	m.enforceQuota()
	if got := names(m); got != "new.mp4 mid.mp4" {
		t.Fatalf("got %q", got)
	}
	write(t, dir, "huge.mp4", 1000, 0)
	m.enforceQuota()
	if got := names(m); got != "huge.mp4" {
		t.Fatalf("the recording just made must survive, got %q", got)
	}
}

func TestPathsStayInsideTheFolder(t *testing.T) {
	root := t.TempDir()
	secret := filepath.Join(root, "secret")
	os.WriteFile(secret, nil, 0o600)
	m := NewManager(filepath.Join(root, "rec"), 0, quiet)
	for _, p := range []string{"../secret", "cam/../../secret", "/../secret", "", ".", ".."} {
		if m.Delete(p) == nil {
			t.Errorf("deleted %q", p)
		}
	}
	if _, err := os.Stat(secret); err != nil {
		t.Fatal("deleted a file outside the folder")
	}
}
