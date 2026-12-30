// Package usbmux reaches the Sightline app on iPhones over USB. Apple's phones
// share one cable between many connections through a service on the computer,
// usbmuxd: part of macOS, installed with iTunes on Windows and with the
// "usbmuxd" package on Linux. The app listens on a port of the phone and the
// hub dials it. See docs/PROTOCOL.md §2.
package usbmux

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AppPort is where the app listens on the phone, for connections from the cable only.
const AppPort = 7701

const (
	pollEvery  = time.Second
	answerIn   = 5 * time.Second
	maxMessage = 1 << 20

	plistVersion = 1
	plistMessage = 8
)

// errRefused means nothing listens on the port: the app is not open.
var errRefused = errors.New("the Sightline app is not open on the iPhone")

// Device is an iPhone or iPad on a cable.
type Device struct {
	ID     int // changes every time it is plugged in
	Serial string
}

// address of usbmuxd. USBMUXD_SOCKET_ADDRESS is what Apple's and the open
// source tools use too: "UNIX:/path" or "host:port".
func address() (network, addr string) {
	if v := os.Getenv("USBMUXD_SOCKET_ADDRESS"); v != "" {
		if p, ok := strings.CutPrefix(v, "UNIX:"); ok {
			return "unix", p
		}
		return "tcp", v
	}
	if runtime.GOOS == "windows" {
		return "tcp", "127.0.0.1:27015"
	}
	return "unix", "/var/run/usbmuxd"
}

// request sends one request and returns the open connection with the answer.
func request(ctx context.Context, kind, args string) (net.Conn, map[string]any, error) {
	network, addr := address()
	conn, err := (&net.Dialer{Timeout: answerIn}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, nil, err
	}
	conn.SetDeadline(time.Now().Add(answerIn))
	err = writeMessage(conn, "<key>MessageType</key><string>"+kind+"</string><key>ProgName</key><string>sightline</string>"+
		"<key>ClientVersionString</key><string>sightline</string>"+args)
	var m map[string]any
	if err == nil {
		m, err = readMessage(conn)
	}
	if err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("usbmuxd: %w", err)
	}
	conn.SetDeadline(time.Time{})
	return conn, m, nil
}

// Devices lists the phones on a cable. Phones that usbmuxd reaches over Wi-Fi
// are left out: only a cable counts as pairing.
func Devices(ctx context.Context) ([]Device, error) {
	conn, m, err := request(ctx, "ListDevices", "")
	if err != nil {
		return nil, err
	}
	conn.Close()
	list, _ := m["DeviceList"].([]any)
	var out []Device
	for _, e := range list {
		d, _ := e.(map[string]any)
		p, _ := d["Properties"].(map[string]any)
		id, ok := d["DeviceID"].(int)
		if !ok || p["ConnectionType"] != "USB" {
			continue
		}
		serial, _ := p["SerialNumber"].(string)
		out = append(out, Device{ID: id, Serial: serial})
	}
	return out, nil
}

// connect opens a connection to a port on the phone.
func connect(ctx context.Context, id, port int) (net.Conn, error) {
	swapped := port&0xff<<8 | port>>8 // usbmuxd wants network byte order
	conn, m, err := request(ctx, "Connect", fmt.Sprintf("<key>DeviceID</key><integer>%d</integer><key>PortNumber</key><integer>%d</integer>", id, swapped))
	if err != nil {
		return nil, err
	}
	switch n, ok := m["Number"].(int); {
	case ok && n == 0:
		return conn, nil // from here on it is the phone
	case ok && n == 3:
		err = errRefused
	default:
		err = fmt.Errorf("usbmuxd cannot reach the iPhone (%v)", m["Number"])
	}
	conn.Close()
	return nil, err
}

// Listener keeps a connection to the app on every iPhone on a cable.
type Listener struct {
	Log *slog.Logger
	// Handle runs one connection to the app and returns when it ends.
	Handle func(net.Conn)
}

// Run looks for phones until ctx ends. It does not wait for open connections.
func (l *Listener) Run(ctx context.Context) {
	var mu sync.Mutex
	busy := map[int]bool{}
	said := map[int]string{}
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	for {
		// ponytail: asks once a second; usbmuxd's "Listen" if a second matters.
		devs, _ := Devices(ctx) // no usbmuxd means no iPhones; doctor explains it
		for _, d := range devs {
			mu.Lock()
			skip := busy[d.ID]
			busy[d.ID] = true
			mu.Unlock()
			if skip {
				continue
			}
			go func() {
				conn, err := connect(ctx, d.ID, AppPort)
				if err == nil {
					l.Handle(conn)
				}
				mu.Lock()
				defer mu.Unlock()
				delete(busy, d.ID)
				if err != nil && err != errRefused && ctx.Err() == nil && said[d.ID] != err.Error() {
					said[d.ID] = err.Error()
					l.Log.Warn("iPhone on USB", "err", err)
				}
			}()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ---- messages: a 16-byte little-endian header and an XML property list ----

func writeMessage(w io.Writer, dict string) error {
	body := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict>` + dict + `</dict></plist>`
	b := make([]byte, 16, 16+len(body))
	binary.LittleEndian.PutUint32(b, uint32(16+len(body)))
	binary.LittleEndian.PutUint32(b[4:], plistVersion)
	binary.LittleEndian.PutUint32(b[8:], plistMessage)
	binary.LittleEndian.PutUint32(b[12:], 1)
	_, err := w.Write(append(b, body...))
	return err
}

// readMessage reads exactly one message: what follows may already be the phone.
func readMessage(r io.Reader) (map[string]any, error) {
	var h [16]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	n := binary.LittleEndian.Uint32(h[:])
	if n < 16 || n > maxMessage || binary.LittleEndian.Uint32(h[8:]) != plistMessage {
		return nil, errors.New("unexpected message")
	}
	body := make([]byte, n-16)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	return parsePlist(body)
}

// parsePlist reads the parts of XML property lists that usbmuxd uses.
func parsePlist(b []byte) (map[string]any, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	for {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		if e, ok := t.(xml.StartElement); ok && e.Name.Local == "dict" {
			v, err := plistValue(d, e, 0)
			m, _ := v.(map[string]any)
			return m, err
		}
	}
}

func plistValue(d *xml.Decoder, e xml.StartElement, depth int) (any, error) {
	if depth > 16 {
		return nil, errors.New("property list is nested too deeply")
	}
	switch e.Name.Local {
	case "dict", "array":
		m, list, key := map[string]any{}, []any{}, ""
		for {
			t, err := d.Token()
			if err != nil {
				return nil, err
			}
			switch t := t.(type) {
			case xml.EndElement:
				if e.Name.Local == "dict" {
					return m, nil
				}
				return list, nil
			case xml.StartElement:
				v, err := plistValue(d, t, depth+1)
				if err != nil {
					return nil, err
				}
				if t.Name.Local == "key" {
					key, _ = v.(string)
				} else {
					m[key] = v
					list = append(list, v)
				}
			}
		}
	case "true", "false":
		return e.Name.Local == "true", d.Skip()
	}
	var s string
	if err := d.DecodeElement(&s, &e); err != nil {
		return nil, err
	}
	if e.Name.Local == "integer" {
		return strconv.Atoi(strings.TrimSpace(s))
	}
	return s, nil
}
