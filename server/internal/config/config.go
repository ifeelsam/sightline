// Package config loads sightline's configuration.
//
// The file format is a deliberately small YAML subset (two levels of
// "key: value", comments, optional quotes) so the binary needs no third-party
// dependencies. Unknown keys are rejected so typos surface immediately.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Transport modes.
const (
	ModeAuto     = "auto"
	ModeUSB      = "usb"
	ModeWireless = "wireless"
	ModeOff      = "off"
)

type Config struct {
	Device  Device
	Camera  Camera
	Server  Server
	Record  Record
	Forward Forward
	Relay   Relay
	ADB     ADB
}

type Device struct {
	// ID is the phone's hardware serial (ro.serialno), which is the same over
	// USB and Wi-Fi. "auto" picks the only phone connected.
	ID string
	// Mode is auto (USB preferred, Wi-Fi fallback), usb or wireless.
	Mode string
	// Failback moves a wireless session back to USB when the cable returns.
	Failback bool
	// WirelessAddress is an optional fixed host:port for wireless debugging.
	WirelessAddress string
	// MDNS lets the relay rediscover wireless debugging after its port changes.
	MDNS bool
}

type Camera struct {
	ID               string
	Facing           string
	Size             string
	FPS              int
	Codec            string
	BitrateWired     int
	BitrateWireless  int
	KeyframeInterval int
	BitrateMode      string
}

// Server holds the hub's listeners and identity.
type Server struct {
	Name    string
	HTTP    string // web UI, API and browser streams
	RTSP    string // RTSP for OBS/VLC; empty disables
	App     string // phone-app connections (Wi-Fi and adb reverse)
	USB     bool   // reach the app over USB on iPhones, and without USB debugging (Linux)
	PIN     string // protects controls and Wi-Fi pairing; "auto" generates one, "off" disables
	DataDir string
}

// Record configures recordings stored on this computer.
type Record struct {
	Dir   string
	MaxGB float64
}

// Forward optionally pushes the default camera to another RTSP server.
type Forward struct {
	URL          string
	WriteTimeout time.Duration
}

type Relay struct {
	StallTimeout  time.Duration
	MinBackoff    time.Duration
	MaxBackoff    time.Duration
	FailbackCheck time.Duration
}

type ADB struct {
	Binary string
}

// Template is the commented default configuration written by `init`.
// Parsing it must yield Defaults(); a test enforces this.
const Template = `# sightline configuration
# Docs: https://github.com/ifeelsam/sightline

device:
  # Hardware serial of the phone (shown by "sightline doctor").
  # "auto" uses the only phone connected to this computer.
  id: auto
  # App-free mode (no Sightline app needed; streams through USB debugging).
  # It pauses by itself while the Sightline app is connected.
  # auto = USB when plugged in, Wi-Fi (wireless debugging) otherwise.
  # usb / wireless = only ever use that transport. off = disable app-free mode.
  mode: auto
  # In auto mode, move back to USB when the cable is plugged in again.
  failback: true
  # Optional fixed wireless-debugging address (host:port). Usually leave empty:
  # the relay finds the phone with mDNS even after its port changes.
  wireless_address: ""
  mdns: true

camera:
  # Use either facing (back/front/external) or a camera id from "sightline cameras".
  facing: back
  id: ""
  # Resolution and frame rate are fixed: the stream never changes them.
  size: 1920x1080
  fps: 30
  # h264 plays everywhere (browsers included); h265 gives more quality per bit.
  codec: h264
  # Encoder bitrate per transport. Resolution and fps stay the same on both.
  bitrate_wired: 20M
  bitrate_wireless: 12M
  # Seconds between keyframes. Lower = faster recovery and faster viewer join.
  keyframe_interval: 1
  # "" (phone default), cbr (steadiest over Wi-Fi) or vbr.
  bitrate_mode: ""

server:
  # Shown in the browser tab and to the phone app.
  name: homelab
  # Web UI, API and browser streams.
  http: ":7702"
  # RTSP for OBS media sources and VLC (rtsp://host:8554/cam/<id>). Empty disables.
  rtsp: ":8554"
  # Where the phone app connects (Wi-Fi, and USB through adb reverse).
  app: ":7701"
  # Also reach the app over USB on iPhones (needs usbmuxd), and on Android phones
  # with USB debugging off (Linux). Those then offer no file transfer while
  # plugged in; false leaves such phones alone.
  usb: true
  # Needed to change camera settings and to pair a phone over Wi-Fi.
  # "auto" makes one up on first start (see the log or "sightline pin"); "off" disables it.
  pin: auto
  # Pairings, the generated PIN and other state. Empty = ~/.local/share/sightline
  data_dir: ""

record:
  # Recordings made here and files uploaded by phones. Empty = <data_dir>/recordings
  dir: ""
  # Delete the oldest files beyond this size (0 = keep everything).
  max_gb: 50

forward:
  # Optionally push the default camera to another RTSP server (e.g. MediaMTX).
  url: ""
  write_timeout: 5s

relay:
  # Restart the camera session if no frame arrives for this long.
  stall_timeout: 5s
  min_backoff: 1s
  max_backoff: 30s
  # How often a wireless session checks whether USB is back (auto mode).
  failback_check: 10s

adb:
  binary: adb
`

func Defaults() Config {
	return Config{
		Device: Device{ID: "auto", Mode: ModeAuto, Failback: true, MDNS: true},
		Camera: Camera{
			Facing: "back", Size: "1920x1080", FPS: 30, Codec: "h264",
			BitrateWired: 20_000_000, BitrateWireless: 12_000_000, KeyframeInterval: 1,
		},
		Server:  Server{Name: "homelab", HTTP: ":7702", RTSP: ":8554", App: ":7701", USB: true, PIN: "auto"},
		Record:  Record{MaxGB: 50},
		Forward: Forward{WriteTimeout: 5 * time.Second},
		Relay: Relay{
			StallTimeout: 5 * time.Second, MinBackoff: time.Second,
			MaxBackoff: 30 * time.Second, FailbackCheck: 10 * time.Second,
		},
		ADB: ADB{Binary: "adb"},
	}
}

// DefaultPath is $XDG_CONFIG_HOME/sightline/config.yaml.
func DefaultPath() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "sightline", "config.yaml")
}

func Load(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()
	cfg, err := Parse(f)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Parse reads a configuration, starting from Defaults(), and validates it.
func Parse(r io.Reader) (Config, error) {
	cfg := Defaults()
	sc := bufio.NewScanner(r)
	section := ""
	n := 0
	for sc.Scan() {
		n++
		raw := strings.TrimRight(sc.Text(), " \t\r")
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indented := raw[0] == ' ' || raw[0] == '\t'
		key, value, ok := strings.Cut(trimmed, ":")
		if !ok {
			return cfg, fmt.Errorf("line %d: expected \"key: value\"", n)
		}
		key = strings.TrimSpace(key)
		value, err := parseValue(value)
		if err != nil {
			return cfg, fmt.Errorf("line %d: %w", n, err)
		}
		if !indented {
			if value != "" {
				return cfg, fmt.Errorf("line %d: top-level %q must be a section", n, key)
			}
			section = key
			if !knownSection(section) {
				return cfg, fmt.Errorf("line %d: unknown section %q", n, section)
			}
			continue
		}
		if section == "" {
			return cfg, fmt.Errorf("line %d: %q is not inside a section", n, key)
		}
		if err := cfg.set(section, key, value); err != nil {
			return cfg, fmt.Errorf("line %d: %s.%s: %w", n, section, key, err)
		}
	}
	if err := sc.Err(); err != nil {
		return cfg, err
	}
	return cfg, cfg.Validate()
}

func knownSection(s string) bool {
	switch s {
	case "device", "camera", "server", "record", "forward", "relay", "adb":
		return true
	}
	return false
}

func parseValue(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	if v[0] == '"' || v[0] == '\'' {
		q := v[0]
		end := strings.IndexByte(v[1:], q)
		if end < 0 {
			return "", errors.New("unterminated quote")
		}
		rest := strings.TrimSpace(v[end+2:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return "", errors.New("unexpected text after quoted value")
		}
		return v[1 : end+1], nil
	}
	if i := strings.Index(v, " #"); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v), nil
}

func (c *Config) set(section, key, v string) error {
	var err error
	switch section + "." + key {
	case "device.id":
		c.Device.ID = v
	case "device.mode":
		c.Device.Mode = v
	case "device.failback":
		c.Device.Failback, err = strconv.ParseBool(v)
	case "device.wireless_address":
		c.Device.WirelessAddress = v
	case "device.mdns":
		c.Device.MDNS, err = strconv.ParseBool(v)
	case "camera.id":
		c.Camera.ID = v
	case "camera.facing":
		c.Camera.Facing = v
	case "camera.size":
		c.Camera.Size = v
	case "camera.fps":
		c.Camera.FPS, err = strconv.Atoi(v)
	case "camera.codec":
		c.Camera.Codec = strings.ToLower(v)
	case "camera.bitrate_wired":
		c.Camera.BitrateWired, err = ParseBitrate(v)
	case "camera.bitrate_wireless":
		c.Camera.BitrateWireless, err = ParseBitrate(v)
	case "camera.keyframe_interval":
		c.Camera.KeyframeInterval, err = strconv.Atoi(v)
	case "camera.bitrate_mode":
		c.Camera.BitrateMode = strings.ToLower(v)
	case "server.name":
		c.Server.Name = v
	case "server.http":
		c.Server.HTTP = v
	case "server.rtsp":
		c.Server.RTSP = v
	case "server.usb":
		c.Server.USB, err = strconv.ParseBool(v)
	case "server.app":
		c.Server.App = v
	case "server.pin":
		c.Server.PIN = v
	case "server.data_dir":
		c.Server.DataDir = v
	case "record.dir":
		c.Record.Dir = v
	case "record.max_gb":
		c.Record.MaxGB, err = strconv.ParseFloat(v, 64)
	case "forward.url":
		c.Forward.URL = v
	case "forward.write_timeout":
		c.Forward.WriteTimeout, err = time.ParseDuration(v)
	case "relay.stall_timeout":
		c.Relay.StallTimeout, err = time.ParseDuration(v)
	case "relay.min_backoff":
		c.Relay.MinBackoff, err = time.ParseDuration(v)
	case "relay.max_backoff":
		c.Relay.MaxBackoff, err = time.ParseDuration(v)
	case "relay.failback_check":
		c.Relay.FailbackCheck, err = time.ParseDuration(v)
	case "adb.binary":
		c.ADB.Binary = v
	default:
		return errors.New("unknown key")
	}
	return err
}

// ParseBitrate accepts plain bits per second or a K/M suffix ("20M").
func ParseBitrate(v string) (int, error) {
	mult := 1
	switch {
	case strings.HasSuffix(v, "M") || strings.HasSuffix(v, "m"):
		mult, v = 1_000_000, v[:len(v)-1]
	case strings.HasSuffix(v, "K") || strings.HasSuffix(v, "k"):
		mult, v = 1_000, v[:len(v)-1]
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid bitrate %q", v)
	}
	return int(f * float64(mult)), nil
}

var (
	sizePattern   = regexp.MustCompile(`^[1-9][0-9]{1,4}x[1-9][0-9]{1,4}$`)
	idPattern     = regexp.MustCompile(`^[A-Za-z0-9._:\-]*$`)
	cameraPattern = regexp.MustCompile(`^[A-Za-z0-9_]*$`)
)

func (c Config) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	switch c.Device.Mode {
	case ModeAuto, ModeUSB, ModeWireless, ModeOff:
	default:
		add("device.mode must be off, auto, usb or wireless")
	}
	if c.Device.ID == "" || !idPattern.MatchString(c.Device.ID) {
		add("device.id must be \"auto\" or a device serial")
	}
	if c.Device.WirelessAddress != "" {
		if _, _, err := net.SplitHostPort(c.Device.WirelessAddress); err != nil {
			add("device.wireless_address must be host:port")
		}
	}
	if !cameraPattern.MatchString(c.Camera.ID) {
		add("camera.id may only contain letters, digits and _")
	}
	if c.Camera.ID == "" {
		switch c.Camera.Facing {
		case "back", "front", "external":
		default:
			add("camera.facing must be back, front or external")
		}
	}
	if !sizePattern.MatchString(c.Camera.Size) {
		add("camera.size must look like 1920x1080")
	}
	if c.Camera.FPS < 1 || c.Camera.FPS > 480 {
		add("camera.fps must be between 1 and 480")
	}
	switch c.Camera.Codec {
	case "h264", "h265":
	default:
		add("camera.codec must be h264 or h265")
	}
	for name, b := range map[string]int{"bitrate_wired": c.Camera.BitrateWired, "bitrate_wireless": c.Camera.BitrateWireless} {
		if b < 100_000 || b > 200_000_000 {
			add("camera.%s must be between 100K and 200M", name)
		}
	}
	if c.Camera.KeyframeInterval < 1 || c.Camera.KeyframeInterval > 60 {
		add("camera.keyframe_interval must be 1-60 seconds")
	}
	switch c.Camera.BitrateMode {
	case "", "cbr", "vbr":
	default:
		add("camera.bitrate_mode must be empty, cbr or vbr")
	}
	if c.Forward.URL != "" {
		if u, err := url.Parse(c.Forward.URL); err != nil || u.Scheme != "rtsp" || u.Host == "" || strings.Trim(u.Path, "/") == "" {
			add("forward.url must be empty or look like rtsp://host:8554/path")
		}
	}
	for name, a := range map[string]string{"server.http": c.Server.HTTP, "server.app": c.Server.App, "server.rtsp": c.Server.RTSP} {
		if a == "" && name != "server.rtsp" {
			add("%s must not be empty", name)
		} else if a != "" {
			if _, _, err := net.SplitHostPort(a); err != nil {
				add("%s must look like :7702 or 0.0.0.0:7702", name)
			}
		}
	}
	if p := c.Server.PIN; p != "auto" && p != "off" && (len(p) < 4 || len(p) > 32) {
		add("server.pin must be auto, off, or 4-32 characters")
	}
	if c.Record.MaxGB < 0 {
		add("record.max_gb must not be negative")
	}
	for name, d := range map[string]time.Duration{
		"forward.write_timeout": c.Forward.WriteTimeout, "relay.stall_timeout": c.Relay.StallTimeout,
		"relay.min_backoff": c.Relay.MinBackoff, "relay.max_backoff": c.Relay.MaxBackoff,
		"relay.failback_check": c.Relay.FailbackCheck,
	} {
		if d <= 0 {
			add("%s must be a positive duration", name)
		}
	}
	if c.Relay.MaxBackoff < c.Relay.MinBackoff {
		add("relay.max_backoff must be at least relay.min_backoff")
	}
	if c.ADB.Binary == "" {
		add("adb.binary must not be empty")
	}
	return errors.Join(errs...)
}

// Bitrate returns the encoder bitrate for a transport.
func (c Camera) Bitrate(wireless bool) int {
	if wireless {
		return c.BitrateWireless
	}
	return c.BitrateWired
}

// DataDir returns the state directory.
func (c Config) DataDir() string {
	if c.Server.DataDir != "" {
		return c.Server.DataDir
	}
	dir := os.Getenv("XDG_DATA_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(dir, "sightline")
}

// RecordDir returns where recordings go.
func (c Config) RecordDir() string {
	if c.Record.Dir != "" {
		return c.Record.Dir
	}
	return filepath.Join(c.DataDir(), "recordings")
}
