package camclient

import (
	"context"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/ifeelsam/sightline/server/internal/wire"
)

// hubEnd is the hub's side of one path.
type hubEnd struct {
	w *wire.Writer
	r *wire.Reader
}

// Both paths connect at once and the hub picks Wi-Fi, then USB. The camera may
// read "Wi-Fi is primary" after "USB is primary"; when Wi-Fi then goes away it
// must return to USB, because the hub will not promote USB a second time.
func TestReturnsToPathTheHubStillCallsPrimary(t *testing.T) {
	for _, how := range []string{"demoted", "closed"} {
		t.Run(how, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c := New(Config{DeviceID: "d", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
			connect := func(kind string) (hubEnd, net.Conn) {
				ln, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer ln.Close()
				go c.runPath(ctx, Dialer{Path: kind, Dial: func(context.Context) (net.Conn, error) {
					return net.Dial("tcp", ln.Addr().String())
				}})
				conn, err := ln.Accept()
				if err != nil {
					t.Fatal(err)
				}
				h := hubEnd{wire.NewWriter(conn), wire.NewReader(conn)}
				if m, err := h.r.Read(); err != nil || m.Type != wire.THello {
					t.Fatalf("no hello: %v", err)
				}
				h.w.WriteJSON(wire.TWelcome, wire.Welcome{Proto: 1, Role: "primary"})
				for i := 0; c.Primary() != kind; i++ {
					if i > 200 {
						t.Fatalf("%s did not become primary", kind)
					}
					time.Sleep(5 * time.Millisecond)
				}
				return h, conn
			}
			usb, usbConn := connect(wire.PathADB)
			defer usbConn.Close()
			wifi, wifiConn := connect(wire.PathWiFi)
			defer wifiConn.Close()
			c.Publish(wire.TrackVideo, wire.KindFrame, wire.FlagKey, 0, []byte("sent over wifi"))
			if how == "demoted" {
				wifi.w.WriteJSON(wire.TControl, wire.Control{"id": 0, "cmd": "set_role", "role": "standby"})
			} else {
				wifiConn.Close()
			}
			usbConn.SetReadDeadline(time.Now().Add(time.Second))
			for {
				m, err := usb.r.Read()
				if err != nil {
					t.Fatalf("no media on USB after Wi-Fi was %s: %v", how, err)
				}
				if m.Type == wire.TMedia {
					return // replayed, so nothing is lost
				}
			}
		})
	}
}
