// Package adb wraps the adb command-line tool. Every command goes through the
// shared adb server, so sightline can run next to other ADB users (such
// as immich-relay) on the same phone.
package adb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Transport kinds.
const (
	USB      = "usb"
	Wireless = "wireless"
	Other    = "other"
)

type Client struct {
	Binary string
}

// Device is one line of `adb devices -l`.
type Device struct {
	Serial      string // adb serial (differs between USB and Wi-Fi)
	State       string // device, unauthorized, offline, no permissions, ...
	Description string
	Model       string
}

// Transport classifies how the device is connected.
func (d Device) Transport() string {
	switch {
	case strings.Contains(d.Serial, "._adb-tls-connect."), isHostPort(d.Serial):
		return Wireless
	case strings.HasPrefix(d.Serial, "emulator-"):
		return Other
	default:
		return USB
	}
}

func (d Device) Ready() bool { return d.State == "device" }

func isHostPort(s string) bool {
	host, port, err := net.SplitHostPort(s)
	if err != nil || host == "" {
		return false
	}
	_, err = strconv.Atoi(port)
	return err == nil
}

var serialPattern = regexp.MustCompile(`^[A-Za-z0-9:._\-\[\]]+$`)

func (c Client) bin() string {
	if c.Binary == "" {
		return "adb"
	}
	return c.Binary
}

// Run executes an adb command and returns its combined output.
func (c Client) Run(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, c.bin(), args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			return "", fmt.Errorf("adb %s: %w", strings.Join(args, " "), err)
		}
		return string(out), fmt.Errorf("adb %s: %s", strings.Join(args, " "), msg)
	}
	return string(out), nil
}

// RunOn executes an adb command against one device.
func (c Client) RunOn(ctx context.Context, serial string, args ...string) (string, error) {
	if !serialPattern.MatchString(serial) {
		return "", fmt.Errorf("invalid adb serial %q", serial)
	}
	return c.Run(ctx, append([]string{"-s", serial}, args...)...)
}

func (c Client) Version(ctx context.Context) (string, error) {
	out, err := c.Run(ctx, "version")
	if err != nil {
		return "", err
	}
	first, _, _ := strings.Cut(out, "\n")
	return strings.TrimSpace(first), nil
}

func (c Client) Devices(ctx context.Context) ([]Device, error) {
	out, err := c.Run(ctx, "devices", "-l")
	if err != nil {
		return nil, err
	}
	return ParseDevices(out), nil
}

// ParseDevices parses `adb devices -l` output.
func ParseDevices(out string) []Device {
	var devs []Device
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || strings.HasPrefix(f[0], "List") || strings.HasPrefix(f[0], "*") {
			continue
		}
		d := Device{Serial: f[0], State: f[1], Description: strings.Join(f[2:], " ")}
		if d.State == "no" && len(f) >= 3 && strings.HasPrefix(f[2], "permissions") {
			d.State, d.Description = "no permissions", strings.Join(f[2:], " ")
		}
		for _, kv := range f[2:] {
			if v, ok := strings.CutPrefix(kv, "model:"); ok {
				d.Model = strings.ReplaceAll(v, "_", " ")
			}
		}
		devs = append(devs, d)
	}
	return devs
}

// Getprop reads one system property.
func (c Client) Getprop(ctx context.Context, serial, prop string) (string, error) {
	out, err := c.RunOn(ctx, serial, "shell", "getprop", prop)
	return strings.TrimSpace(out), err
}

// HardwareSerial returns ro.serialno, which identifies the phone across
// transports (its USB and wireless adb serials differ).
func (c Client) HardwareSerial(ctx context.Context, serial string) (string, error) {
	for _, prop := range []string{"ro.serialno", "ro.boot.serialno"} {
		v, err := c.Getprop(ctx, serial, prop)
		if err != nil {
			return "", err
		}
		if v != "" && v != "unknown" {
			return v, nil
		}
	}
	return serial, nil
}

// SDK returns the Android API level.
func (c Client) SDK(ctx context.Context, serial string) (int, error) {
	v, err := c.Getprop(ctx, serial, "ro.build.version.sdk")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(v)
}

// Push copies a buffer to the device through a temporary local file.
func (c Client) Push(ctx context.Context, serial string, data []byte, remote string) error {
	f, err := os.CreateTemp("", "sightline-*.jar")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if _, err := c.RunOn(ctx, serial, "push", f.Name(), remote); err != nil {
		return fmt.Errorf("push server to phone: %w", err)
	}
	return nil
}

// RemoteSHA256 returns the checksum of a file on the device ("" if missing).
func (c Client) RemoteSHA256(ctx context.Context, serial, remote string) string {
	out, err := c.RunOn(ctx, serial, "shell", "sha256sum "+remote+" 2>/dev/null")
	if err != nil {
		return ""
	}
	f := strings.Fields(out)
	if len(f) == 0 || len(f[0]) != 64 {
		return ""
	}
	return f[0]
}

// Forward allocates a local TCP port forwarded to a device abstract socket.
func (c Client) Forward(ctx context.Context, serial, abstractName string) (int, error) {
	out, err := c.RunOn(ctx, serial, "forward", "tcp:0", "localabstract:"+abstractName)
	if err != nil {
		return 0, err
	}
	port, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil || port <= 0 || port > 65535 {
		return 0, fmt.Errorf("unexpected adb forward output %q", strings.TrimSpace(out))
	}
	return port, nil
}

func (c Client) RemoveForward(serial string, port int) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = c.RunOn(ctx, serial, "forward", "--remove", "tcp:"+strconv.Itoa(port))
}

// Shell starts a long-running shell command. Its output goes to w.
func (c Client) Shell(ctx context.Context, serial, command string, w io.Writer) (*exec.Cmd, error) {
	if !serialPattern.MatchString(serial) {
		return nil, fmt.Errorf("invalid adb serial %q", serial)
	}
	cmd := exec.CommandContext(ctx, c.bin(), "-s", serial, "shell", command)
	cmd.Stdout, cmd.Stderr = w, w
	cmd.WaitDelay = 2 * time.Second
	return cmd, cmd.Start()
}

// Service is a wireless-debugging endpoint advertised over mDNS.
type Service struct {
	Instance string // adb-<serial>-<random>
	Type     string
	Address  string // ip:port
}

// HardwareSerial returns the serial encoded in the instance name.
func (s Service) HardwareSerial() string {
	name := strings.TrimPrefix(s.Instance, "adb-")
	if i := strings.LastIndex(name, "-"); i > 0 {
		return name[:i]
	}
	return name
}

// MDNSServices lists wireless-debugging endpoints seen on the network.
func (c Client) MDNSServices(ctx context.Context) ([]Service, error) {
	out, err := c.Run(ctx, "mdns", "services")
	if err != nil {
		return nil, err
	}
	return ParseMDNS(out), nil
}

func ParseMDNS(out string) []Service {
	var svcs []Service
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || !strings.HasPrefix(f[1], "_adb-tls-connect.") {
			continue
		}
		if !isHostPort(f[2]) {
			continue
		}
		svcs = append(svcs, Service{Instance: f[0], Type: f[1], Address: f[2]})
	}
	return svcs
}

// Connect asks the adb server to connect to a wireless endpoint.
func (c Client) Connect(ctx context.Context, addr string) error {
	if !isHostPort(addr) {
		return fmt.Errorf("invalid wireless address %q", addr)
	}
	out, err := c.Run(ctx, "connect", addr)
	if err != nil {
		return err
	}
	// adb connect exits 0 even when it fails.
	if strings.Contains(out, "connected to") {
		return nil
	}
	return errors.New(strings.TrimSpace(out))
}
