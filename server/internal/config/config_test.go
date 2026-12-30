package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestTemplateMatchesDefaults(t *testing.T) {
	cfg, err := Parse(strings.NewReader(Template))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg, Defaults()) {
		t.Fatalf("template and defaults differ:\n%+v\n%+v", cfg, Defaults())
	}
}

func TestParseOverrides(t *testing.T) {
	in := `
device:
  id: "R58M123ABC"   # quoted with comment
  mode: wireless
camera:
  size: 1280x720
  fps: 60
  codec: H265
  bitrate_wireless: 8.5M
relay:
  stall_timeout: 3s
`
	cfg, err := Parse(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Device.ID != "R58M123ABC" || cfg.Device.Mode != ModeWireless {
		t.Fatalf("device: %+v", cfg.Device)
	}
	if cfg.Camera.Size != "1280x720" || cfg.Camera.FPS != 60 || cfg.Camera.Codec != "h265" || cfg.Camera.BitrateWireless != 8_500_000 {
		t.Fatalf("camera: %+v", cfg.Camera)
	}
	if cfg.Relay.StallTimeout != 3*time.Second {
		t.Fatalf("relay: %+v", cfg.Relay)
	}
}

func TestParseErrors(t *testing.T) {
	cases := map[string]string{
		"unknown key":     "camera:\n  colour: red\n",
		"unknown section": "video:\n  fps: 30\n",
		"bad mode":        "device:\n  mode: bluetooth\n",
		"bad size":        "camera:\n  size: big\n",
		"bad url":         "forward:\n  url: http://x/y\n",
		"no section":      "  fps: 30\n",
		"bad quote":       "camera:\n  id: \"abc\n",
	}
	for name, in := range cases {
		if _, err := Parse(strings.NewReader(in)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestParseBitrate(t *testing.T) {
	for in, want := range map[string]int{"20M": 20_000_000, "500k": 500_000, "1000000": 1_000_000} {
		got, err := ParseBitrate(in)
		if err != nil || got != want {
			t.Errorf("%s: got %d, %v", in, got, err)
		}
	}
}
