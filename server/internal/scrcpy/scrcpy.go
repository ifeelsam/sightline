// Package scrcpy launches the scrcpy server on a phone in camera mode and
// decodes its video stream. Only the server half of scrcpy is used: it is
// embedded in this binary and pushed over ADB, so nothing is installed on the
// phone and no scrcpy client is needed on the computer.
//
// The server and this client must speak the same protocol version, so the
// server is pinned (Version) and verified by checksum before use.
package scrcpy

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"strings"
)

// Version is the pinned scrcpy server version. The server refuses to start if
// the version argument does not match its own.
const Version = "5.0.1"

// ServerSHA256 is the checksum of scrcpy-server-v5.0.1 from the upstream
// GitHub release (https://github.com/Genymobile/scrcpy/releases/tag/v5.0.1).
const ServerSHA256 = "764eb6f79811d5211fe9df341120882ba9994c7a61b897d7bf3fb662e53bc536"

// RemotePath is where the server is pushed on the phone.
const RemotePath = "/data/local/tmp/sightline-server.jar"

//go:embed scrcpy-server-v5.0.1
var ServerJar []byte

// VerifyServer checks the embedded server against the pinned checksum.
func VerifyServer() error {
	sum := sha256.Sum256(ServerJar)
	if got := hex.EncodeToString(sum[:]); got != ServerSHA256 {
		return fmt.Errorf("embedded scrcpy server checksum mismatch: got %s, want %s", got, ServerSHA256)
	}
	return nil
}

// CameraOptions selects the camera stream. Every field is validated by the
// config package before it reaches the shell command line.
type CameraOptions struct {
	ID               string // camera id; takes precedence over Facing
	Facing           string // back, front or external
	Size             string // WIDTHxHEIGHT
	FPS              int
	Codec            string // h264 or h265
	Bitrate          int    // bits per second
	KeyframeInterval int    // seconds
	BitrateMode      string // "", "cbr" or "vbr"
}

// SocketName is the abstract socket the server listens on for a session id.
func SocketName(scid uint32) string {
	return fmt.Sprintf("scrcpy_%08x", scid)
}

// StreamCommand is the `adb shell` command that starts a camera stream.
// The server waits for one connection on SocketName(scid) (forward tunnel),
// sends a dummy byte, the codec id, then session and media packets.
func StreamCommand(scid uint32, o CameraOptions) string {
	args := []string{
		"scid=" + fmt.Sprintf("%08x", scid),
		"log_level=info",
		"video=true", "audio=false", "control=false",
		"tunnel_forward=true",
		"send_device_meta=false", "send_dummy_byte=true",
		"send_frame_meta=true", "send_stream_meta=true",
		"cleanup=false",
		"video_source=camera",
		"camera_size=" + o.Size,
		fmt.Sprintf("camera_fps=%d", o.FPS),
		"video_codec=" + o.Codec,
		fmt.Sprintf("video_bit_rate=%d", o.Bitrate),
	}
	if o.ID != "" {
		args = append(args, "camera_id="+o.ID)
	} else {
		args = append(args, "camera_facing="+o.Facing)
	}
	// MediaCodec format keys, passed through by the server.
	codecOpts := []string{fmt.Sprintf("i-frame-interval:int=%d", o.KeyframeInterval)}
	switch o.BitrateMode {
	case "cbr":
		codecOpts = append(codecOpts, "bitrate-mode:int=2") // BITRATE_MODE_CBR
	case "vbr":
		codecOpts = append(codecOpts, "bitrate-mode:int=1") // BITRATE_MODE_VBR
	}
	args = append(args, "video_codec_options="+strings.Join(codecOpts, ","))
	return serverInvocation(args)
}

// ListCamerasCommand prints the phone's cameras (and sizes) and exits.
func ListCamerasCommand(sizes bool) string {
	args := []string{"log_level=info", "cleanup=false", "list_cameras=true"}
	if sizes {
		args = append(args, "list_camera_sizes=true")
	}
	return serverInvocation(args)
}

func serverInvocation(args []string) string {
	return "CLASSPATH=" + RemotePath + " app_process / com.genymobile.scrcpy.Server " + Version + " " + strings.Join(args, " ")
}
