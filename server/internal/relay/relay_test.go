package relay

import (
	"errors"
	"strings"
	"testing"

	"github.com/ifeelsam/sightline/server/internal/adb"
	"github.com/ifeelsam/sightline/server/internal/config"
)

func TestPick(t *testing.T) {
	usb := candidate{ADBSerial: "R58", HWSerial: "R58", Transport: adb.USB}
	wifi := candidate{ADBSerial: "192.168.1.20:37123", HWSerial: "R58", Transport: adb.Wireless}
	other := candidate{ADBSerial: "XYZ", HWSerial: "XYZ", Transport: adb.USB}

	dev := func(id, mode string) config.Device { return config.Device{ID: id, Mode: mode} }

	cases := []struct {
		name  string
		cands []candidate
		dev   config.Device
		want  string
		err   string
	}{
		{"auto prefers usb", []candidate{wifi, usb}, dev("auto", "auto"), "R58", ""},
		{"auto falls back to wifi", []candidate{wifi}, dev("auto", "auto"), wifi.ADBSerial, ""},
		{"usb only", []candidate{wifi}, dev("auto", "usb"), "", "no phone"},
		{"wireless only", []candidate{usb, wifi}, dev("auto", "wireless"), wifi.ADBSerial, ""},
		{"same phone twice is one phone", []candidate{usb, wifi}, dev("auto", "auto"), "R58", ""},
		{"two phones need an id", []candidate{usb, other}, dev("auto", "auto"), "", "set device.id"},
		{"id selects phone", []candidate{usb, other, wifi}, dev("XYZ", "auto"), "XYZ", ""},
		{"id not present", []candidate{usb}, dev("XYZ", "auto"), "", "no phone"},
		{"nothing connected", nil, dev("auto", "auto"), "", "no phone"},
	}
	for _, c := range cases {
		got, err := pick(c.cands, c.dev)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: err %v, want %q", c.name, err, c.err)
			}
			continue
		}
		if err != nil || got.ADBSerial != c.want {
			t.Errorf("%s: got %q, %v; want %q", c.name, got.ADBSerial, err, c.want)
		}
	}
	if _, err := pick(nil, dev("auto", "auto")); !errors.Is(err, errNoPhone) {
		t.Error("missing phone must wrap errNoPhone")
	}
}

func TestParseCaps(t *testing.T) {
	caps := string(parseCaps(`List of cameras:
    --camera-id=0    (back, 4032x3024, fps=[15, 24, 30, 60])
        - 1920x1080
        - 1280x720
    --camera-id=1    (front, 3264x2448, fps=[15, 30])
        - 1920x1080`))
	for _, want := range []string{`"id":"0"`, `"facing":"back"`, `"sizes":["1920x1080","1280x720"]`, `"fps":[15,24,30,60]`, `"id":"1"`} {
		if !strings.Contains(caps, want) {
			t.Errorf("caps lacks %s: %s", want, caps)
		}
	}
}

func TestLogRing(t *testing.T) {
	l := newLogRing(5)
	l.Write([]byte("[server] INFO: Device: x\n[server] ERROR: Camera size 9999x9999 not supp"))
	l.Write([]byte("orted\n"))
	if got := l.errors(); got != "ERROR: Camera size 9999x9999 not supported" {
		t.Fatalf("got %q", got)
	}
}
