package aoa

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/ifeelsam/sightline/server/internal/wire"
)

// fakePhone plays the kernel's side of a USB phone.
type fakePhone struct {
	mu      sync.Mutex
	mode    int // 0 normal, 1 accessory, 2 unplugged
	adb     bool
	strings [6]string
	opened  int
	in, out chan []byte // transfers from and to the phone
}

func (f *fakePhone) list() ([]info, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch f.mode {
	case 0:
		d := info{key: "001/001", serial: "S", ifaces: []iface{{class: 6, subclass: 1, protocol: 1}}}
		if f.adb {
			d.ifaces = append(d.ifaces, iface{class: 0xff, subclass: 0x42, protocol: 1})
		}
		return []info{d, {key: "001/009", serial: "stick", ifaces: []iface{{class: 8}}}}, nil
	case 1:
		return []info{{key: "001/002", serial: "S", vendor: googleID, product: 0x2d00, ifaces: []iface{{class: 0xff, subclass: 0xff, in: 0x81, out: 1, packet: 512}}}}, nil
	}
	return nil, nil
}

func (f *fakePhone) open(d info) (port, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened++
	if d.serial != "S" {
		panic("opened something that is not a phone")
	}
	return f, nil
}

func (f *fakePhone) control(in bool, req byte, value, index uint16, data []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch req {
	case reqProtocol:
		data[0] = 2
		return 2, nil
	case reqString:
		f.strings[index] = string(data[:len(data)-1])
	case reqStart:
		f.mode = 1
	}
	return len(data), nil
}

func (f *fakePhone) claim(int) error { return nil }
func (f *fakePhone) Close() error    { return nil }

func (f *fakePhone) bulk(ep byte, data []byte, timeout time.Duration) (int, error) {
	t := time.After(timeout)
	if ep&0x80 != 0 {
		select {
		case b, ok := <-f.in:
			if !ok {
				return 0, os.ErrClosed
			}
			return copy(data, b), nil
		case <-t:
			return 0, errTimeout
		}
	}
	select {
	case f.out <- bytes.Clone(data):
		return len(data), nil
	case <-t:
		return 0, errTimeout
	}
}

func message(t byte, payload string) []byte {
	var b bytes.Buffer
	wire.NewWriter(&b).Write(t, 0, []byte(payload))
	return b.Bytes()
}

func listen(t *testing.T, f *fakePhone, handle func(net.Conn)) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	l := &Listener{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Handle: handle, sys: f}
	done := make(chan struct{})
	go func() { l.Run(ctx); close(done) }()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(8 * time.Second):
			t.Error("did not stop")
		}
	}
}

func TestSwitchesAPhoneAndTalksToTheApp(t *testing.T) {
	f := &fakePhone{in: make(chan []byte, 10), out: make(chan []byte, 100)}
	// What an earlier connection left in the cable, then a HELLO.
	f.in <- []byte("half a video frame")
	f.in <- message(wire.TPing, "0123456789abcdef")
	hello := message(wire.THello, `{"proto":1}`)
	f.in <- hello
	conns := make(chan net.Conn, 2)
	release := make(chan struct{})
	defer listen(t, f, func(c net.Conn) { conns <- c; <-release })()

	c := <-conns
	if f.strings[0] != "Sightline" || f.strings[1] != "Hub" {
		t.Fatalf("introduced itself as %q", f.strings)
	}
	r := wire.NewReader(c)
	if m, err := r.Read(); err != nil || m.Type != wire.THello {
		t.Fatalf("first message %v %v", m.Type, err)
	}
	// A message larger than a transfer, with the empty transfer that ends full ones.
	big := message(wire.TMedia, string(make([]byte, 40000)))
	f.in <- big[:transfer]
	f.in <- nil
	f.in <- big[transfer : 2*transfer]
	f.in <- big[2*transfer:]
	if m, err := r.Read(); err != nil || len(m.Payload) != 40000 {
		t.Fatalf("big message: %d bytes, %v", len(m.Payload), err)
	}
	for len(f.out) > 0 {
		<-f.out // pings that went out before
	}
	// No transfer may consist of full packets only, or the phone waits for more.
	want := bytes.Repeat([]byte("x"), 2*transfer)
	go c.Write(want)
	var got []byte
	for len(got) < len(want) {
		part := <-f.out
		if len(part)%512 == 0 {
			t.Errorf("transfer of %d bytes", len(part))
		}
		got = append(got, part...)
	}
	c.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if _, err := c.Read(make([]byte, 1)); err == nil || !err.(net.Error).Timeout() {
		t.Errorf("deadline: %v", err)
	}
	// The app starts over: that ends this connection, and needs no replugging.
	c.SetReadDeadline(time.Now().Add(time.Second))
	f.in <- hello
	if _, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("after a new HELLO: %v", err)
	}
	close(release)
	if m, err := wire.NewReader(<-conns).Read(); err != nil || m.Type != wire.THello {
		t.Fatalf("second connection: %v %v", m.Type, err)
	}
}

func TestLeavesPhonesWithDebuggingAlone(t *testing.T) {
	f := &fakePhone{adb: true}
	stop := listen(t, f, nil)
	time.Sleep(100 * time.Millisecond)
	stop()
	if f.opened != 0 {
		t.Error("touched a phone that uses adb")
	}
}

func TestDoesNotSwitchAgainWithoutTheApp(t *testing.T) {
	l := &Listener{leave: map[string]time.Time{"S": time.Now().Add(time.Minute)}, sys: &fakePhone{}}
	if err := l.device(context.Background(), info{serial: "S"}); err != nil || l.sys.(*fakePhone).opened != 0 {
		t.Error("switched the phone again")
	}
}
