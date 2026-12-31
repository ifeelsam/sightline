// Command sightline is the Sightline hub: it receives phone cameras (the
// Sightline app over USB and Wi-Fi, or app-free mode through ADB) and serves
// them to browsers, OBS, VLC and recordings.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/ifeelsam/sightline/server/internal/adb"
	"github.com/ifeelsam/sightline/server/internal/aoa"
	"github.com/ifeelsam/sightline/server/internal/config"
	"github.com/ifeelsam/sightline/server/internal/hub"
	"github.com/ifeelsam/sightline/server/internal/ingest"
	"github.com/ifeelsam/sightline/server/internal/mdns"
	"github.com/ifeelsam/sightline/server/internal/record"
	"github.com/ifeelsam/sightline/server/internal/relay"
	"github.com/ifeelsam/sightline/server/internal/rtsp"
	"github.com/ifeelsam/sightline/server/internal/scrcpy"
	"github.com/ifeelsam/sightline/server/internal/usbmux"
	"github.com/ifeelsam/sightline/server/internal/web"
	"github.com/ifeelsam/sightline/server/internal/wire"
)

var version = "dev"

const usage = `sightline - use phones as cameras for OBS, calls, recording and the browser

Usage:
  sightline run                    start the hub (what the service runs)
  sightline init [-force]          write a config file
  sightline doctor                 check adb, phones, ports and settings
  sightline pin                    show the PIN for controls and Wi-Fi pairing
  sightline cameras                list a USB phone's cameras (app-free mode)
  sightline pair HOST:PORT [CODE]  pair wireless debugging (app-free mode over Wi-Fi)
  sightline webcam                 show a camera as a webcam for calls (Linux, needs ffmpeg)
  sightline usb-rule | sudo sh     allow USB phones without USB debugging (Linux, once)
  sightline version

Common flag: -config PATH (default %s)
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, usage, config.DefaultPath())
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "run":
		err = cmdRun(args)
	case "doctor":
		err = cmdDoctor(args)
	case "cameras":
		err = cmdCameras(args)
	case "init":
		err = cmdInit(args)
	case "pair":
		err = cmdPair(args)
	case "webcam":
		err = cmdWebcam(args)
	case "usb-rule":
		err = cmdUSBRule()
	case "pin":
		err = cmdPIN(args)
	case "version", "-v", "--version":
		fmt.Printf("sightline %s (scrcpy server %s)\n", version, scrcpy.Version)
	case "help", "-h", "--help":
		fmt.Printf(usage, config.DefaultPath())
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n"+usage, cmd, config.DefaultPath())
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func flags(name string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	path := fs.String("config", config.DefaultPath(), "config file")
	return fs, path
}

// loadConfig reads the config file, falling back to defaults when it does
// not exist (so `doctor` works before `init`).
func loadConfig(path string) (config.Config, bool, error) {
	cfg, err := config.Load(path)
	if errors.Is(err, os.ErrNotExist) {
		return config.Defaults(), false, nil
	}
	return cfg, err == nil, err
}

// resolvePIN returns the effective PIN ("" when disabled).
func resolvePIN(cfg config.Config) (string, error) {
	switch cfg.Server.PIN {
	case "off":
		return "", nil
	case "auto":
		p := filepath.Join(cfg.DataDir(), "pin")
		if b, err := os.ReadFile(p); err == nil && len(strings.TrimSpace(string(b))) >= 4 {
			return strings.TrimSpace(string(b)), nil
		}
		n, _ := rand.Int(rand.Reader, big.NewInt(1_000_000))
		pin := fmt.Sprintf("%06d", n.Int64())
		if err := os.MkdirAll(cfg.DataDir(), 0o700); err != nil {
			return "", err
		}
		return pin, os.WriteFile(p, []byte(pin+"\n"), 0o600)
	default:
		return cfg.Server.PIN, nil
	}
}

// loadHubID returns this hub's stable random id, creating it on first start.
func loadHubID(dir string) (string, error) {
	p := filepath.Join(dir, "hub-id")
	if b, err := os.ReadFile(p); err == nil && len(strings.TrimSpace(string(b))) == 16 {
		return strings.TrimSpace(string(b)), nil
	}
	b := make([]byte, 8)
	rand.Read(b)
	id := hex.EncodeToString(b)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return id, os.WriteFile(p, []byte(id+"\n"), 0o600)
}

func cmdRun(args []string) error {
	fs, path := flags("run")
	level := fs.String("log-level", "info", "debug, info, warn or error")
	debugSource := fs.String("debug-source", "", "app-free mode reads a scrcpy-format stream from HOST:PORT instead of a phone (testing)")
	child := fs.Bool("until-stdin-closes", false, "stop when standard input closes: for apps that run the hub")
	fs.Parse(args)

	cfg, found, err := loadConfig(*path)
	if err != nil {
		return err
	}
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(*level)); err != nil {
		return fmt.Errorf("invalid -log-level %q", *level)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
	if !found {
		log.Info("no config file; using defaults", "path", *path)
	}
	if err := scrcpy.VerifyServer(); err != nil {
		return err
	}
	pin, err := resolvePIN(cfg)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *child {
		go func() { io.Copy(io.Discard, os.Stdin); stop() }()
	}

	hubID, err := loadHubID(cfg.DataDir())
	if err != nil {
		return err
	}

	h := hub.New()
	rec := record.NewManager(cfg.RecordDir(), int64(cfg.Record.MaxGB*1e9), log)

	// Phone-app connections.
	in, err := ingest.New(ingest.Config{HubName: cfg.Server.Name, HubID: hubID, PIN: pin, DataDir: cfg.DataDir(), FilesDir: cfg.RecordDir()}, h, log)
	if err != nil {
		return err
	}
	appLn, err := net.Listen("tcp", cfg.Server.App)
	if err != nil {
		return portError("phone app", "server.app", cfg.Server.App, err)
	}
	go in.Serve(appLn)
	usbCtx, stopUSB := context.WithCancel(context.Background())
	defer stopUSB()
	usbDone := make(chan struct{})
	go func() {
		defer close(usbDone)
		if cfg.Server.USB {
			iphones := &usbmux.Listener{Log: log, Handle: func(c net.Conn) { in.Handle(c, wire.PathUSBMux) }}
			go iphones.Run(usbCtx)
			usb := &aoa.Listener{Log: log, Handle: func(c net.Conn) { in.Handle(c, wire.PathAOA) }}
			usb.Run(usbCtx)
		}
	}()

	// App-free mode (scrcpy over ADB), paused while an app camera is online.
	var relayDone chan struct{}
	if cfg.Device.Mode != config.ModeOff || *debugSource != "" {
		cam := h.Camera("usb", "Phone (app-free)", "scrcpy")
		r := relay.New(cfg, cam, log)
		r.DebugSource = *debugSource
		r.Pause = func() bool {
			for _, c := range h.List() {
				if c.Online && c.Platform != "scrcpy" {
					return true
				}
			}
			return false
		}
		relayDone = make(chan struct{})
		go func() { r.Run(ctx); close(relayDone) }()
	}
	if cfg.Device.Mode != config.ModeOff && *debugSource == "" {
		go keepADBReverse(ctx, adb.Client{Binary: cfg.ADB.Binary}, cfg.Server.App, log)
	}

	// RTSP for OBS/VLC.
	rtspPort := 0
	if cfg.Server.RTSP != "" {
		ln, err := net.Listen("tcp", cfg.Server.RTSP)
		if err != nil {
			return portError("RTSP", "server.rtsp", cfg.Server.RTSP, err)
		}
		rtspPort = ln.Addr().(*net.TCPAddr).Port
		go (&rtsp.Server{Hub: h, Log: log}).Serve(ln)
	}
	if cfg.Forward.URL != "" {
		go forward(ctx, h, cfg, log)
	}

	// Web UI and API.
	ws := web.New(web.Config{Name: cfg.Server.Name, PIN: pin, SecretDir: cfg.DataDir(), RTSPPort: rtspPort, Version: version, Pairings: in}, h, rec,
		func(id string) map[string]any { return map[string]any{"paths": in.Paths(id)} }, log)
	httpLn, err := net.Listen("tcp", cfg.Server.HTTP)
	if err != nil {
		return portError("web page", "server.http", cfg.Server.HTTP, err)
	}
	srv := &http.Server{Handler: ws.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(httpLn)

	var mdnsDone chan struct{}
	if app := appLn.Addr().(*net.TCPAddr); !app.IP.IsLoopback() {
		mdnsDone = make(chan struct{})
		svc := mdns.Service{Instance: cfg.Server.Name + " " + hubID[:4], Type: "_sightline._tcp", Host: "sightline-" + hubID[:8], Port: app.Port,
			TXT: []string{"name=" + cfg.Server.Name, "id=" + hubID, fmt.Sprintf("app_port=%d", app.Port), fmt.Sprintf("http_port=%d", httpLn.Addr().(*net.TCPAddr).Port)}}
		go func() { mdns.Advertise(ctx, svc, log); close(mdnsDone) }()
	}

	log.Info("sightline is running", "version", version, "web", "http://"+displayAddr(httpLn.Addr()), "app_port", appLn.Addr().String(),
		"rtsp_port", rtspPort, "recordings", cfg.RecordDir())
	if pin != "" {
		log.Info("PIN for controls and Wi-Fi pairing", "pin", pin)
	}
	<-ctx.Done()
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv.Shutdown(shut)
	for _, c := range h.List() {
		if rec.Status(c.ID).Recording {
			rec.Stop(c.ID)
		}
	}
	appLn.Close()
	in.Shutdown()
	stopUSB()
	// Let app-free mode close the camera on the phone, and mDNS say goodbye.
	for _, done := range []chan struct{}{relayDone, mdnsDone, usbDone} {
		if done != nil {
			select {
			case <-done:
			case <-shut.Done():
			}
		}
	}
	return nil
}

func displayAddr(a net.Addr) string {
	ta, ok := a.(*net.TCPAddr)
	if !ok || !ta.IP.IsUnspecified() {
		return a.String()
	}
	return fmt.Sprintf("localhost:%d", ta.Port)
}

// keepADBReverse makes the app port reachable from every USB phone at
// 127.0.0.1, so the Sightline app connects over the cable with no setup.
func keepADBReverse(ctx context.Context, c adb.Client, appAddr string, log *slog.Logger) {
	_, port, _ := net.SplitHostPort(appAddr)
	if _, err := exec.LookPath(c.Binary); err != nil {
		log.Info("adb not found: USB connections for the phone app need it (Wi-Fi still works)")
		return
	}
	done := map[string]bool{}
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		devs, err := c.Devices(cctx)
		seen := map[string]bool{}
		if err == nil {
			for _, d := range devs {
				if !d.Ready() || d.Transport() != adb.USB {
					continue
				}
				seen[d.Serial] = true
				if done[d.Serial] {
					continue
				}
				if _, err := c.RunOn(cctx, d.Serial, "reverse", "tcp:"+port, "tcp:"+port); err == nil {
					done[d.Serial] = true
					log.Info("USB phone can reach the hub", "device", d.Serial, "model", d.Model)
				}
			}
		}
		cancel()
		for s := range done {
			if !seen[s] {
				delete(done, s)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// forward pushes the default camera to an external RTSP server.
func forward(ctx context.Context, h *hub.Hub, cfg config.Config, log *slog.Logger) {
	for ctx.Err() == nil {
		c := h.Get("default")
		if c == nil || !c.Snapshot().Online {
			time.Sleep(2 * time.Second)
			continue
		}
		err := forwardOnce(ctx, c, cfg)
		log.Warn("forward ended", "err", err)
		time.Sleep(2 * time.Second)
	}
}

func forwardOnce(ctx context.Context, c *hub.Camera, cfg config.Config) error {
	sub := c.Subscribe(256, true)
	defer sub.Close()
	var pub *rtsp.Publisher
	defer func() {
		if pub != nil {
			pub.Close()
		}
	}()
	var ps h26xParams
	var t0 int64 = -1
	gen := -1
	for {
		select {
		case <-ctx.Done():
			return nil
		case f := <-sub.C:
			if f.Event != nil || f.Track != wire.TrackVideo {
				continue
			}
			info := c.Info()
			if info.Video == nil {
				continue
			}
			if f.Config {
				ps = h26xParams{}
				ps.Extract(info.Video.Codec, splitAnnexB(f.Data))
				continue
			}
			if pub == nil || gen != info.Gen {
				if !f.Key || !ps.Complete(info.Video.Codec) {
					continue
				}
				if pub != nil {
					pub.Close()
				}
				var err error
				pub, err = rtsp.Dial(cfg.Forward.URL, rtsp.Track{Codec: info.Video.Codec, Params: ps}, cfg.Forward.WriteTimeout, "sightline/"+version)
				if err != nil {
					return err
				}
				gen, t0 = info.Gen, f.PTS
			}
			nalus := prependParams(info.Video.Codec, ps, splitAnnexB(f.Data), f.Key)
			if err := pub.WriteAU(nalus, uint32((f.PTS-t0)*90/1000)); err != nil {
				return err
			}
		}
	}
}

func cmdPIN(args []string) error {
	fs, path := flags("pin")
	fs.Parse(args)
	cfg, _, err := loadConfig(*path)
	if err != nil {
		return err
	}
	pin, err := resolvePIN(cfg)
	if err != nil {
		return err
	}
	if pin == "" {
		fmt.Println("The PIN is turned off (server.pin: off): anyone on your network can change camera settings.")
		return nil
	}
	fmt.Println(pin)
	return nil
}

func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	u.User = url.User(u.User.Username())
	return u.String()
}

// doctor output helpers.
func ok(format string, a ...any)   { fmt.Printf("  ✓ "+format+"\n", a...) }
func bad(format string, a ...any)  { fmt.Printf("  ✗ "+format+"\n", a...) }
func warn(format string, a ...any) { fmt.Printf("  ! "+format+"\n", a...) }
func hint(format string, a ...any) { fmt.Printf("      "+format+"\n", a...) }

func cmdDoctor(args []string) error {
	fs, path := flags("doctor")
	fs.Parse(args)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	problems := 0

	fmt.Println("Config")
	cfg, found, err := loadConfig(*path)
	switch {
	case err != nil:
		bad("%v", err)
		return errors.New("fix the config file first")
	case !found:
		warn("no config at %s (using defaults; run \"sightline init\")", *path)
	default:
		ok("%s", *path)
	}
	if err := scrcpy.VerifyServer(); err != nil {
		bad("%v", err)
		problems++
	} else {
		ok("embedded camera server (scrcpy %s) verified", scrcpy.Version)
	}

	if phones := aoa.Phones(); len(phones) > 0 && cfg.Server.USB {
		fmt.Println("Phones without USB debugging")
		for _, p := range phones {
			if p.Allowed {
				ok("%s: open the Sightline app on it to stream", nonEmpty(p.Model, "phone"))
				continue
			}
			bad("%s: this user may not use its USB port", nonEmpty(p.Model, "phone"))
			hint("run: sightline usb-rule | sudo sh")
			problems++
		}
	}

	iphones, muxErr := usbmux.Devices(ctx)
	if len(iphones) > 0 && cfg.Server.USB {
		fmt.Println("iPhones")
		ok("%d on a cable: open the Sightline app on it to stream", len(iphones))
	}

	fmt.Println("ADB")
	client := adb.Client{Binary: cfg.ADB.Binary}
	v, err := client.Version(ctx)
	if err != nil && len(iphones) > 0 && problems == 0 {
		warn("adb not usable: %v (only Android phones need it)", err)
		return nil
	}
	if err != nil {
		bad("adb not usable: %v", err)
		hint("install Android platform-tools (Arch: android-tools, Debian/Ubuntu: adb)")
		return errors.New("adb is required")
	}
	ok("%s", v)

	fmt.Println("Phones")
	phones, devs, err := relay.Inspect(ctx, client)
	if err != nil {
		bad("%v", err)
		return err
	}
	for _, d := range devs {
		switch d.State {
		case "unauthorized":
			bad("%s is unauthorized", d.Serial)
			hint("unlock the phone and accept the \"Allow USB debugging\" prompt")
			problems++
		case "no permissions":
			bad("%s: this user cannot access the USB device", d.Serial)
			hint("install your distribution's android udev rules and replug (Arch: android-udev)")
			problems++
		case "offline":
			warn("%s is offline (replug, or toggle debugging)", d.Serial)
		}
	}
	if len(phones) == 0 && len(iphones) > 0 && problems == 0 {
		ok("no Android phone with USB debugging, only the iPhone")
		return nil
	}
	if len(phones) == 0 {
		bad("no phone connected")
		hint("USB: enable Developer options > USB debugging and plug the phone in")
		hint("Wi-Fi: enable Developer options > Wireless debugging, then \"sightline pair\"")
		if muxErr != nil {
			hint("iPhone over USB: install usbmuxd (Linux: the usbmuxd package; Windows: iTunes)")
		}
		return errors.New("no phone found")
	}
	for _, p := range phones {
		var ts []string
		for t, s := range p.Transports {
			ts = append(ts, t+"="+s)
		}
		sort.Strings(ts)
		ok("%s  id=%s  Android API %d  [%s]", nonEmpty(p.Model, "phone"), p.HWSerial, p.SDK, strings.Join(ts, " "))
		if p.SDK > 0 && p.SDK < 31 {
			bad("camera streaming needs Android 12 (API 31) or newer")
			problems++
		}
		if len(p.Transports) > 1 {
			warn("this phone is connected over USB and Wi-Fi at once. sightline handles that,")
			hint("but tools that use \"the only connected device\" (e.g. immich-relay with")
			hint("device_serial: auto) will see two devices: give them the USB serial %s", p.Transports[adb.USB])
		}
	}

	fmt.Println("Selection")
	serial, transport, err := relay.Pick(phones, cfg.Device)
	if err != nil {
		bad("%v", err)
		problems++
	} else {
		ok("would stream over %s using %s (mode %s)", transport, serial, cfg.Device.Mode)
		fmt.Println("Camera")
		list, err := relay.ListCameras(ctx, client, serial, false)
		if err != nil {
			bad("could not list cameras: %v", err)
			problems++
		} else {
			for _, line := range strings.Split(list, "\n") {
				fmt.Println("    " + line)
			}
			if cfg.Camera.ID != "" {
				ok("configured: camera id %s, %s @ %d fps, %s", cfg.Camera.ID, cfg.Camera.Size, cfg.Camera.FPS, cfg.Camera.Codec)
			} else {
				ok("configured: %s camera, %s @ %d fps, %s", cfg.Camera.Facing, cfg.Camera.Size, cfg.Camera.FPS, cfg.Camera.Codec)
			}
			hint("\"sightline cameras\" shows every supported size and frame rate")
		}
	}

	fmt.Println("Ports")
	for name, addr := range map[string]string{"web UI": cfg.Server.HTTP, "phone app": cfg.Server.App, "RTSP": cfg.Server.RTSP} {
		if addr == "" {
			continue
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			warn("%s port %s is in use (fine if sightline is already running)", name, addr)
			continue
		}
		ln.Close()
		ok("%s port %s is free", name, addr)
	}

	if problems > 0 {
		return fmt.Errorf("%d problem(s) found", problems)
	}
	fmt.Println("\nAll good. Start it with \"sightline run\" or the systemd service.")
	return nil
}

func nonEmpty(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func cmdCameras(args []string) error {
	fs, path := flags("cameras")
	fs.Parse(args)
	cfg, _, err := loadConfig(*path)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	client := adb.Client{Binary: cfg.ADB.Binary}
	phones, _, err := relay.Inspect(ctx, client)
	if err != nil {
		return err
	}
	serial, _, err := relay.Pick(phones, cfg.Device)
	if err != nil {
		return err
	}
	list, err := relay.ListCameras(ctx, client, serial, true)
	fmt.Println(list)
	return err
}

// portError explains a port that cannot be opened, and which setting moves it.
func portError(what, setting, addr string, err error) error {
	if errors.Is(err, syscall.EADDRINUSE) {
		return fmt.Errorf("%s port %s is used by another program; change %s in the settings file", what, addr, setting)
	}
	return fmt.Errorf("%s port: %w", what, err)
}

// cmdUSBRule prints a script that lets this user's group open phones on USB.
func cmdUSBRule() error {
	if runtime.GOOS != "linux" {
		return errors.New("only needed on Linux")
	}
	u, err := user.Current()
	if err != nil {
		return err
	}
	if u.Uid == "0" {
		return errors.New("run it as your normal user, with sudo only after the pipe: sightline usb-rule | sudo sh")
	}
	fmt.Printf(`cat > /etc/udev/rules.d/70-sightline.rules <<'EOF'
# Lets the Sightline hub reach phones over USB: file transfer mode, then accessory mode.
SUBSYSTEM=="usb", ENV{DEVTYPE}=="usb_device", ENV{ID_USB_INTERFACES}=="*:060101:*|*:ffff00:*", GROUP="%s", MODE="0660"
SUBSYSTEM=="usb", ENV{DEVTYPE}=="usb_device", ATTR{idVendor}=="18d1", ATTR{idProduct}=="2d0[0-5]", GROUP="%[1]s", MODE="0660"
EOF
udevadm control --reload
echo "Done. Unplug the phone and plug it in again."
`, u.Gid)
	return nil
}

func cmdInit(args []string) error {
	fs, path := flags("init")
	force := fs.Bool("force", false, "overwrite an existing config")
	fs.Parse(args)
	if _, err := os.Stat(*path); err == nil && !*force {
		return fmt.Errorf("%s already exists (use -force to overwrite)", *path)
	}
	content := config.Template
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if phones, _, err := relay.Inspect(ctx, adb.Client{Binary: "adb"}); err == nil && len(phones) == 1 {
		content = strings.Replace(content, "  id: auto\n", "  id: "+phones[0].HWSerial+"\n", 1)
		fmt.Printf("Detected %s (id %s).\n", nonEmpty(phones[0].Model, "phone"), phones[0].HWSerial)
	} else {
		fmt.Println("No single phone detected; device.id stays \"auto\".")
	}
	if _, err := config.Parse(strings.NewReader(content)); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(*path, []byte(content), 0o600); err != nil {
		return err
	}
	fmt.Printf("Wrote %s\nNext: sightline doctor\n", *path)
	return nil
}

func cmdPair(args []string) error {
	fs, path := flags("pair")
	fs.Parse(args)
	if fs.NArg() < 1 {
		return errors.New(`usage: sightline pair HOST:PORT [CODE]
  On the phone: Developer options > Wireless debugging > Pair device with pairing code.
  Use the IP address & port and the six-digit code shown in that dialog.`)
	}
	cfg, _, err := loadConfig(*path)
	if err != nil {
		return err
	}
	pairArgs := append([]string{"pair"}, fs.Args()...)
	cmd := exec.Command(cfg.ADB.Binary, pairArgs...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("adb pair: %w", err)
	}
	fmt.Println("Paired. Waiting for the phone to appear on the network...")
	client := adb.Client{Binary: cfg.ADB.Binary}
	host, _, _ := net.SplitHostPort(fs.Arg(0))
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if svcs, err := client.MDNSServices(ctx); err == nil {
			for _, s := range svcs {
				if strings.HasPrefix(s.Address, host+":") {
					if err := client.Connect(ctx, s.Address); err == nil {
						cancel()
						fmt.Printf("Connected over Wi-Fi to %s (id %s).\n", s.Address, s.HardwareSerial())
						fmt.Println("The relay will find it again by itself, even when its port changes.")
						return nil
					}
				}
			}
		}
		cancel()
		time.Sleep(time.Second)
	}
	fmt.Println("Pairing worked, but the phone was not seen over mDNS yet.")
	fmt.Println("Connect once by hand with: adb connect IP:PORT (the port on the Wireless debugging screen)")
	return nil
}
