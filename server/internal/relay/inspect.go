package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ifeelsam/sightline/server/internal/adb"
	"github.com/ifeelsam/sightline/server/internal/config"
	"github.com/ifeelsam/sightline/server/internal/scrcpy"
)

// EnsureServer pushes the embedded camera server unless the phone already
// has the same build.
func EnsureServer(ctx context.Context, c adb.Client, serial string) error {
	if c.RemoteSHA256(ctx, serial, scrcpy.RemotePath) == scrcpy.ServerSHA256 {
		return nil
	}
	return c.Push(ctx, serial, scrcpy.ServerJar, scrcpy.RemotePath)
}

// ListCameras returns the phone's camera list as printed by the server.
func ListCameras(ctx context.Context, c adb.Client, serial string, sizes bool) (string, error) {
	if err := EnsureServer(ctx, c, serial); err != nil {
		return "", err
	}
	out, err := c.RunOn(ctx, serial, "shell", scrcpy.ListCamerasCommand(sizes))
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		line = strings.TrimPrefix(line, "[server] ")
		line = strings.TrimPrefix(line, "INFO: ")
		if strings.HasPrefix(line, "Device: ") || strings.TrimSpace(line) == "" {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n"), err
}

// Phone describes one connected phone for `doctor`.
type Phone struct {
	HWSerial   string
	Model      string
	SDK        int
	Transports map[string]string // transport -> adb serial
}

// Inspect groups ready adb devices by phone.
func Inspect(ctx context.Context, c adb.Client) ([]Phone, []adb.Device, error) {
	devs, err := c.Devices(ctx)
	if err != nil {
		return nil, nil, err
	}
	byHW := map[string]*Phone{}
	var order []string
	for _, d := range devs {
		if !d.Ready() || d.Transport() == adb.Other {
			continue
		}
		hw, err := c.HardwareSerial(ctx, d.Serial)
		if err != nil {
			continue
		}
		p, ok := byHW[hw]
		if !ok {
			sdk, _ := c.SDK(ctx, d.Serial)
			p = &Phone{HWSerial: hw, Model: d.Model, SDK: sdk, Transports: map[string]string{}}
			byHW[hw] = p
			order = append(order, hw)
		}
		p.Transports[d.Transport()] = d.Serial
	}
	phones := make([]Phone, 0, len(order))
	for _, hw := range order {
		phones = append(phones, *byHW[hw])
	}
	return phones, devs, nil
}

// Pick exposes the transport choice for `doctor`.
func Pick(phones []Phone, d config.Device) (adbSerial, transport string, err error) {
	var cands []candidate
	for _, p := range phones {
		for t, s := range p.Transports {
			cands = append(cands, candidate{ADBSerial: s, HWSerial: p.HWSerial, Transport: t, Model: p.Model})
		}
	}
	c, err := pick(cands, d)
	return c.ADBSerial, c.Transport, err
}

// parseCaps turns scrcpy's camera listing into the caps JSON used by the UI.
//
//	--camera-id=0    (back, 4032x3024, fps=[15, 24, 30, 60])
//	    - 1920x1080
func parseCaps(list string) json.RawMessage {
	type camCaps struct {
		ID     string   `json:"id"`
		Facing string   `json:"facing"`
		Name   string   `json:"name"`
		Sizes  []string `json:"sizes"`
		FPS    []int    `json:"fps"`
	}
	var cams []*camCaps
	var cur *camCaps
	for _, line := range strings.Split(list, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "--camera-id=") {
			f := strings.Fields(t)
			cur = &camCaps{ID: strings.TrimPrefix(f[0], "--camera-id=")}
			if i := strings.Index(t, "("); i >= 0 {
				inner := strings.TrimSuffix(t[i+1:], ")")
				parts := strings.SplitN(inner, ",", 2)
				cur.Facing = strings.TrimSpace(parts[0])
				cur.Name = cur.Facing
				if j := strings.Index(inner, "fps=["); j >= 0 {
					for _, n := range strings.Split(strings.TrimSuffix(inner[j+5:], "]"), ",") {
						var v int
						if _, err := fmt.Sscan(strings.TrimSpace(n), &v); err == nil {
							cur.FPS = append(cur.FPS, v)
						}
					}
				}
			}
			cams = append(cams, cur)
			continue
		}
		if cur != nil && strings.HasPrefix(t, "- ") {
			sz := strings.TrimSpace(strings.TrimPrefix(t, "- "))
			if strings.Count(sz, "x") == 1 && !strings.Contains(sz, " ") {
				cur.Sizes = append(cur.Sizes, sz)
			}
		}
		if strings.Contains(t, "High speed") {
			cur = nil // stop collecting: high-speed sizes need special flags
		}
	}
	b, _ := json.Marshal(map[string]any{"cameras": cams, "codecs": []string{"h264", "h265"}, "max_bitrate": 100_000_000,
		"snapshot": false, "record": false, "audio": false})
	return b
}
