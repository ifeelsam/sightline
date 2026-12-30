package hub

import (
	"testing"

	"github.com/ifeelsam/sightline/server/internal/wire"
)

func vf(key bool, pts int64) *Frame {
	return &Frame{Track: wire.TrackVideo, Key: key, PTS: pts, Data: []byte{1}}
}

func TestLateJoinerGetsConfigAndGOP(t *testing.T) {
	c := New().Camera("a", "A", "test")
	c.Publish(&Frame{Track: wire.TrackVideo, Config: true, Data: []byte{0x67}})
	c.Publish(vf(true, 0))
	c.Publish(vf(false, 1))
	c.Publish(vf(true, 2))
	c.Publish(vf(false, 3))
	s := c.Subscribe(8, true)
	defer s.Close()
	got := []*Frame{<-s.C, <-s.C, <-s.C}
	if !got[0].Config || got[1].PTS != 2 || !got[1].Key || got[2].PTS != 3 {
		t.Fatalf("unexpected start: %+v %+v %+v", got[0], got[1], got[2])
	}
}

func TestSlowSubscriberSkipsToKeyframe(t *testing.T) {
	c := New().Camera("a", "A", "test")
	s := c.Subscribe(2, true) // capacity 4: queue + room for two configs
	defer s.Close()
	for i := int64(0); i < 4; i++ {
		c.Publish(vf(i == 0, i))
	}
	c.Publish(vf(false, 4)) // queue full: dropped, now waits for a key
	for i := 0; i < 4; i++ {
		<-s.C
	}
	c.Publish(vf(false, 5)) // skipped: not a keyframe
	c.Publish(vf(true, 6))
	if f := <-s.C; f.PTS != 6 {
		t.Fatalf("expected resume at keyframe 6, got %d", f.PTS)
	}
	if s.Dropped != 1 {
		t.Fatalf("dropped %d", s.Dropped)
	}
}

func TestConfigChangeForcesKeyframe(t *testing.T) {
	c := New().Camera("a", "A", "test")
	c.Publish(&Frame{Track: wire.TrackVideo, Config: true, Data: []byte{1}})
	c.Publish(vf(true, 0))
	s := c.Subscribe(8, true)
	defer s.Close()
	<-s.C
	<-s.C
	gen := c.Info().Gen
	c.Publish(&Frame{Track: wire.TrackVideo, Config: true, Data: []byte{2}})
	if c.Info().Gen == gen {
		t.Fatal("gen did not change")
	}
	<-s.C // the new config
	c.Publish(vf(false, 1))
	c.Publish(vf(true, 2))
	if f := <-s.C; f.PTS != 2 {
		t.Fatalf("expected keyframe after config change, got %d", f.PTS)
	}
}

func TestDefaultCameraPrefersOnline(t *testing.T) {
	h := New()
	h.Camera("a", "A", "test")
	b := h.Camera("b", "B", "test")
	b.SetOnline(true, "wifi")
	if h.Get("default") != b || h.Get("sightline") != b || h.Get("nope") != nil {
		t.Fatal("default selection")
	}
}
