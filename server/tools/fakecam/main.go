// Command fakecam pretends to be the Sightline phone app: it streams a clip
// (H.264/H.265 Annex-B, optional AAC ADTS audio) to a hub over the Sightline
// Wire Protocol, on one or more paths, and answers controls. Use it to test
// the hub without a phone.
//
//	ffmpeg -f lavfi -i testsrc2=size=1280x720:rate=30 -t 10 -c:v libx264 -g 30 -bf 0 -f h264 v.h264
//	ffmpeg -f lavfi -i sine=frequency=440:sample_rate=48000 -t 10 -c:a aac -ac 1 -f adts a.aac
//	go run ./tools/fakecam -video v.h264 -audio a.aac -usb 127.0.0.1:7701 -wifi 127.0.0.1:7701 -pin 123456
package main

import (
	"context"
	"flag"
	"log"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"github.com/ifeelsam/sightline/server/internal/aac"
	"github.com/ifeelsam/sightline/server/internal/camclient"
	"github.com/ifeelsam/sightline/server/internal/h26x"
	"github.com/ifeelsam/sightline/server/internal/wire"
)

func main() {
	video := flag.String("video", "", "Annex-B video file")
	audio := flag.String("audio", "", "ADTS AAC file (optional)")
	codec := flag.String("codec", "h264", "h264 or h265")
	size := flag.String("size", "1280x720", "size reported to the hub")
	fps := flag.Int("fps", 30, "frame rate")
	usb := flag.String("usb", "", "hub address to use as the USB (adb reverse) path")
	wifi := flag.String("wifi", "", "hub address to use as the Wi-Fi path")
	pin := flag.String("pin", "", "hub PIN (Wi-Fi pairing)")
	id := flag.String("id", "fakecam-1", "device id")
	name := flag.String("name", "Fake phone", "camera name")
	flag.Parse()

	vb, err := os.ReadFile(*video)
	if err != nil {
		log.Fatal(err)
	}
	cfgNALs, aus, keys := split(*codec, vb)
	var aframes [][]byte
	var asc []byte
	var rate, ch int
	if *audio != "" {
		ab, err := os.ReadFile(*audio)
		if err != nil {
			log.Fatal(err)
		}
		if aframes, asc, rate, ch, err = aac.ParseADTS(ab); err != nil {
			log.Fatal(err)
		}
	}
	var w, h int
	if _, err := fmtSscan(*size, &w, &h); err != nil {
		log.Fatal("bad -size")
	}

	var mu sync.Mutex
	state := map[string]any{"camera_id": "0", "size": *size, "fps": *fps, "codec": *codec, "bitrate": 8_000_000,
		"zoom": 1.0, "torch": false, "focus": map[string]any{"mode": "continuous"}, "exposure": map[string]any{"ev": 0.0, "lock": false},
		"mic": *audio != "", "battery": 87, "charging": true, "temperature": 34.0, "recording": map[string]any{"state": "stopped"}}
	var cam *camclient.Client
	cam = camclient.New(camclient.Config{
		DeviceID: *id, Name: *name, Platform: "test", PIN: *pin,
		Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})),
		OnControl: func(cmd wire.Control) error {
			mu.Lock()
			defer mu.Unlock()
			log.Printf("control: %v", cmd)
			switch cmd["cmd"] {
			case "set":
				for k, v := range cmd {
					if k != "cmd" && k != "id" {
						state[k] = v
					}
				}
			case "record_start":
				state["recording"] = map[string]any{"state": "recording", "since": time.Now().UTC().Format(time.RFC3339)}
			case "record_stop":
				state["recording"] = map[string]any{"state": "stopped"}
			}
			go cam.SetState(copyMap(state, &mu))
			return nil
		},
	})
	caps := map[string]any{"cameras": []map[string]any{{"id": "0", "facing": "back", "name": "Back", "sizes": []string{*size}, "fps": []int{*fps},
		"zoom": []float64{1, 8}, "torch": true, "focus_modes": []string{"continuous", "auto", "locked", "manual"}, "min_focus_distance": 10.0,
		"ev": []float64{-2, 2}, "ev_step": 0.5, "awb_lock": true, "stabilization": []string{"off", "on"}}},
		"codecs": []string{*codec}, "max_bitrate": 40_000_000, "snapshot": true, "record": true, "audio": *audio != ""}
	streams := wire.Streams{Video: &wire.VideoInfo{Codec: *codec, Width: w, Height: h, FPS: *fps, Bitrate: 8_000_000}}
	if asc != nil {
		streams.Audio = &wire.AudioInfo{Codec: "aac", SampleRate: rate, Channels: ch, Bitrate: 128_000}
	}
	cam.SetStreams(streams)
	cam.SetState(copyMap(state, &mu))

	var dialers []camclient.Dialer
	dial := func(addr string) func(ctx context.Context) (net.Conn, error) {
		return func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		}
	}
	if *usb != "" {
		dialers = append(dialers, camclient.Dialer{Path: wire.PathADB, Dial: dial(*usb)})
	}
	if *wifi != "" {
		dialers = append(dialers, camclient.Dialer{Path: wire.PathWiFi, Dial: dial(*wifi)})
	}
	if len(dialers) == 0 {
		log.Fatal("give -usb and/or -wifi")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go cam.Run(ctx, dialers)
	cam.SetCaps(caps)

	cam.Publish(wire.TrackVideo, wire.KindConfig, 0, 0, cfgNALs)
	if asc != nil {
		cam.Publish(wire.TrackAudio, wire.KindConfig, 0, 0, asc)
	}
	start := time.Now()
	vi, ai := 0, 0
	vstep := time.Second / time.Duration(*fps)
	var astep time.Duration
	if rate > 0 {
		astep = time.Duration(1024 * int64(time.Second) / int64(rate))
	}
	for ctx.Err() == nil {
		vt := time.Duration(vi) * vstep
		at := time.Duration(1 << 62)
		if asc != nil {
			at = time.Duration(ai) * astep
		}
		next := min(vt, at)
		time.Sleep(time.Until(start.Add(next)))
		if vt <= at {
			flags := byte(0)
			if keys[vi%len(aus)] {
				flags = wire.FlagKey
			}
			cam.Publish(wire.TrackVideo, wire.KindFrame, flags, int64(vt/time.Microsecond), aus[vi%len(aus)])
			vi++
		} else {
			cam.Publish(wire.TrackAudio, wire.KindFrame, 0, int64(at/time.Microsecond), aframes[ai%len(aframes)])
			ai++
		}
	}
}

func copyMap(m map[string]any, mu *sync.Mutex) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

func fmtSscan(s string, w, h *int) (int, error) {
	a, b, ok := strings.Cut(s, "x")
	if !ok {
		return 0, os.ErrInvalid
	}
	var err error
	if *w, err = atoi(a); err != nil {
		return 0, err
	}
	*h, err = atoi(b)
	return 2, err
}

func atoi(s string) (int, error) {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, os.ErrInvalid
		}
		n = n*10 + int(c-'0')
	}
	return n, nil
}

// split returns the parameter sets (Annex-B) and the access units.
func split(codec string, buf []byte) ([]byte, [][]byte, []bool) {
	var cfg []byte
	var aus [][]byte
	var keys []bool
	for _, n := range h26x.SplitAnnexB(buf) {
		if h26x.IsParamSet(codec, n) {
			if len(aus) == 0 {
				cfg = append(append(cfg, 0, 0, 0, 1), n...)
			}
			continue
		}
		var vcl, key, first bool
		if codec == "h265" {
			t := h26x.H265Type(n)
			vcl, key, first = t < 32, t >= 16 && t <= 21, t < 32 && n[2]&0x80 != 0
		} else {
			t := h26x.H264Type(n)
			vcl, key, first = t >= 1 && t <= 5, t == 5, t >= 1 && t <= 5 && n[1]&0x80 != 0
		}
		if !vcl {
			continue
		}
		if first {
			aus = append(aus, nil)
			keys = append(keys, key)
		}
		aus[len(aus)-1] = append(append(aus[len(aus)-1], 0, 0, 0, 1), n...)
	}
	return cfg, aus, keys
}
