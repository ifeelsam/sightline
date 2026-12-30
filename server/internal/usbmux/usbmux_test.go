package usbmux

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReachesTheAppOnTheCable(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "mux") // a socket's path must be short
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s")
	t.Setenv("USBMUXD_SOCKET_ADDRESS", "UNIX:"+sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	app, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := app.Addr().String()
	app.Close() // the app is not open yet
	go Fake(ln, addr)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	devs, err := Devices(ctx)
	if err != nil || len(devs) != 1 || devs[0].Serial != "FAKE3" {
		t.Fatalf("devices %v, %v; want only the one on the cable", devs, err)
	}
	if _, err := connect(ctx, 3, AppPort); err != errRefused {
		t.Fatalf("app not open: got %v", err)
	}

	got := make(chan string, 10)
	l := Listener{Log: slog.New(slog.DiscardHandler), Handle: func(c net.Conn) {
		defer c.Close()
		fmt.Fprintln(c, "hello")
		s, _ := bufio.NewReader(c).ReadString('\n')
		got <- s
	}}
	go l.Run(ctx)
	time.Sleep(50 * time.Millisecond)
	if app, err = net.Listen("tcp", addr); err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	for range 2 { // the hub comes back after a connection ends
		c, err := app.Accept()
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(c, io.LimitReader(c, 6))
		c.Close()
		select {
		case s := <-got:
			if s != "hello\n" {
				t.Fatalf("got %q back from the phone", s)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the hub never reached the app")
		}
	}
}

func TestPlist(t *testing.T) {
	m, err := parsePlist([]byte(`<?xml version="1.0"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>N</key><integer>7</integer><key>L</key><array><dict><key>S</key><string>a&amp;b</string></dict><true/></array></dict></plist>`))
	l, _ := m["L"].([]any)
	if err != nil || m["N"] != 7 || len(l) != 2 || l[0].(map[string]any)["S"] != "a&b" || l[1] != true {
		t.Fatalf("%v, %v", m, err)
	}
	for _, bad := range []string{"", "<plist>", "<dict><key>a</key>", "<dict><key>N</key><integer>x</integer></dict>"} {
		if _, err := parsePlist([]byte(bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
