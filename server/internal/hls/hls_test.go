package hls

import (
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ifeelsam/sightline/server/internal/hub"
	"github.com/ifeelsam/sightline/server/internal/wire"
)

// feed publishes n seconds of video with one keyframe a second.
func feed(c *hub.Camera, level byte, from, n int64) {
	c.Publish(&hub.Frame{Track: wire.TrackVideo, Config: true, Data: []byte{0, 0, 0, 1, 0x67, 0x64, 0, level, 0xac, 0, 0, 0, 1, 0x68, 0xee, 0x3c}})
	for i := from * 30; i < (from+n)*30; i++ {
		nal := byte(0x41)
		if i%30 == 0 {
			nal = 0x65
		}
		c.Publish(&hub.Frame{Track: wire.TrackVideo, Key: i%30 == 0, PTS: i * 1e6 / 30, Data: []byte{0, 0, 0, 1, nal, 0x80, 1, 2}})
	}
}

func TestPlaylist(t *testing.T) {
	h := hub.New()
	c := h.Camera("cam", "Cam", "test")
	c.SetStreams(wire.Streams{Video: &wire.VideoInfo{Codec: "h264", Width: 640, Height: 360, FPS: 30}})
	s := &Server{Hub: h, Idle: 200 * time.Millisecond}
	mux := http.NewServeMux()
	mux.Handle("GET /hls/{id}/{file}", s)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	get := func(name string) (int, string) {
		r, err := http.Get(srv.URL + "/hls/" + name)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b)
	}
	// until reads the playlist until it matches; the packager runs on its own.
	until := func(re string) string {
		t.Helper()
		var p string
		for range 200 {
			if _, p = get("cam/index.m3u8"); regexp.MustCompile(re).MatchString(p) {
				return p
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("playlist never matched %s:\n%s", re, p)
		return ""
	}

	go func() { time.Sleep(50 * time.Millisecond); feed(c, 0x28, 0, 3) }() // the first request waits for video
	p := until(`(?s)(EXTINF:1\.00000.*){2}`)
	if strings.Contains(p, "DISCONTINUITY\n") || !strings.Contains(p, "TARGETDURATION:1\n") {
		t.Error(p)
	}
	for _, f := range regexp.MustCompile(`init-\d+\.mp4|\d+\.m4s`).FindAllString(p, -1) {
		want := "moof"
		if strings.HasPrefix(f, "init") {
			want = "moov"
		}
		if code, body := get("cam/" + f); code != 200 || !strings.Contains(body, want) {
			t.Errorf("%s: %d, no %s", f, code, want)
		}
	}
	feed(c, 0x33, 3, 3) // new video settings need a new header
	p = until(`(?s)EXT-X-DISCONTINUITY\n#EXT-X-MAP.*EXTINF`)
	if strings.Count(p, "EXT-X-MAP") != 2 {
		t.Error(p)
	}
	feed(c, 0x33, 6, 30)
	time.Sleep(100 * time.Millisecond)
	s.mu.Lock()
	st := s.streams["cam"]
	s.mu.Unlock()
	st.mu.Lock()
	n := len(st.segs)
	st.mu.Unlock()
	if n > kept {
		t.Errorf("%d segments in memory", n)
	}

	time.Sleep(400 * time.Millisecond)
	if v := c.Snapshot().Viewers; v != 0 {
		t.Errorf("still packaging without viewers (%d)", v)
	}
	if code, _ := get("nope/index.m3u8"); code != 404 {
		t.Error(code)
	}
	if code, _ := get("cam/1.m4s"); code != 404 {
		t.Error(code)
	}
}
