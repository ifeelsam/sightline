package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"
)

const webcamSetup = `%s does not exist. Create the virtual webcam first:

  sudo apt install v4l2loopback-dkms      # Debian/Ubuntu; Arch: v4l2loopback-dkms, Fedora: RPM Fusion
  echo 'options v4l2loopback video_nr=10 card_label=Sightline exclusive_caps=1' | sudo tee /etc/modprobe.d/sightline.conf
  echo v4l2loopback | sudo tee /etc/modules-load.d/sightline.conf
  sudo modprobe v4l2loopback

The last two files bring it back after a restart`

// cmdWebcam shows a camera as a webcam (Linux, v4l2loopback). One ffmpeg
// decodes the hub's RTSP stream, another feeds the device. Frames pass through
// here so the device keeps a picture while the phone is away: call apps drop a
// webcam that stops sending.
func cmdWebcam(args []string) error {
	fs, path := flags("webcam")
	device := fs.String("device", "/dev/video10", "v4l2loopback device")
	camera := fs.String("camera", "default", "camera id, as in the web page's address")
	size := fs.String("size", "1280x720", "size of the webcam; other shapes get black bars")
	fps := fs.Int("fps", 30, "frame rate of the webcam")
	url := fs.String("url", "", "RTSP address, when the hub is another computer")
	fs.Parse(args)

	if runtime.GOOS != "linux" {
		return errors.New("the webcam command needs Linux; on Windows and macOS use OBS Virtual Camera, see docs/GUIDE.md")
	}
	var w, h int
	if n, _ := fmt.Sscanf(*size, "%dx%d", &w, &h); n != 2 || w < 16 || h < 16 || w > 7680 || h > 7680 || w%2 != 0 || h%2 != 0 {
		return errors.New("-size must look like 1280x720, with even numbers")
	}
	if *fps < 1 || *fps > 240 {
		return errors.New("-fps must be between 1 and 240")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return errors.New("ffmpeg is needed: install it with your package manager")
	}
	if _, err := os.Stat(*device); err != nil {
		return fmt.Errorf(webcamSetup, *device)
	}
	if *url == "" {
		cfg, _, err := loadConfig(*path)
		if err != nil {
			return err
		}
		if cfg.Server.RTSP == "" {
			return errors.New("RTSP is turned off: set rtsp under server: in the config")
		}
		host, port, _ := net.SplitHostPort(cfg.Server.RTSP)
		if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
			host = "127.0.0.1"
		}
		*url = "rtsp://" + net.JoinHostPort(host, port) + "/cam/" + *camera
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rate := fmt.Sprint(*fps)
	out := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-loglevel", "error", "-f", "rawvideo", "-pix_fmt", "yuv420p", "-s", *size, "-r", rate, "-i", "pipe:0",
		"-f", "v4l2", *device)
	var problem bytes.Buffer
	out.Stderr = &problem
	pipe, err := out.StdinPipe()
	if err != nil {
		return err
	}
	if err := out.Start(); err != nil {
		return err
	}
	fmt.Printf("Webcam %s shows %s. Press Ctrl+C to stop.\n", *device, *url)
	filter := fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%[1]d:%[2]d:(ow-iw)/2:(oh-ih)/2,format=yuv420p", w, h)
	err = feedWebcam(ctx, pipe, w, h, func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-loglevel", "quiet", "-nostdin", "-rtsp_transport", "tcp",
			"-fflags", "nobuffer", "-flags", "low_delay", "-analyzeduration", "1000000", "-i", *url,
			"-an", "-vf", filter, "-r", rate, "-f", "rawvideo", "pipe:1")
	})
	pipe.Close()
	werr := out.Wait()
	if ctx.Err() != nil {
		return nil
	}
	if msg := strings.TrimSpace(problem.String()); msg != "" {
		return fmt.Errorf("cannot write to %s: %s", *device, msg)
	}
	return errors.Join(err, werr)
}

const (
	webcamRepeat = 200 * time.Millisecond // resend the last picture when no new one came
	webcamStall  = 10 * time.Second       // then reconnect
)

// feedWebcam writes yuv420p frames to out until writing fails or ctx ends.
// decoder makes the command that prints frames; it is restarted when it ends.
func feedWebcam(ctx context.Context, out io.Writer, w, h int, decoder func(context.Context) *exec.Cmd) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	last := make([]byte, w*h*3/2) // black until the first picture
	for i := range last {
		last[i] = 128
		if i < w*h {
			last[i] = 16
		}
	}
	// Two buffers go back and forth, so nothing is allocated per frame.
	frames, free := make(chan []byte), make(chan []byte, 1)
	free <- make([]byte, len(last))
	go func() {
		for ctx.Err() == nil {
			runDecoder(ctx, decoder, frames, free)
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}()
	live := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case f := <-frames:
			last, f = f, last
			free <- f
			if !live {
				live = true
				fmt.Println("Camera connected.")
			}
		case <-time.After(webcamRepeat):
			if live {
				live = false
				fmt.Println("No picture from the camera. Waiting for it to come back...")
			}
		}
		if _, err := out.Write(last); err != nil {
			return err
		}
	}
}

func runDecoder(ctx context.Context, decoder func(context.Context) *exec.Cmd, frames chan<- []byte, free chan []byte) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := decoder(ctx)
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return
	}
	defer cmd.Wait()
	defer cancel()
	stall := time.AfterFunc(webcamStall, cancel)
	defer stall.Stop()
	for {
		var buf []byte
		select {
		case buf = <-free:
		case <-ctx.Done():
			return
		}
		if _, err := io.ReadFull(stdout, buf); err != nil {
			free <- buf
			return
		}
		stall.Reset(webcamStall)
		select {
		case frames <- buf:
		case <-ctx.Done():
			free <- buf
			return
		}
	}
}
