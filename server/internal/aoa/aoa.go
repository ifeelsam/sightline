// Package aoa connects to phones over USB without USB debugging, using the
// Android Open Accessory protocol: the hub asks the phone to treat it as an
// accessory, Android opens the Sightline app, and both then share one pair of
// bulk endpoints. See docs/PROTOCOL.md §2.
package aoa

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ifeelsam/sightline/server/internal/wire"
)

// How the hub introduces itself. The app's accessory filter must match
// manufacturer and model (android/app/src/main/res/xml/accessory.xml).
var identity = []string{"Sightline", "Hub", "Sightline hub", "1", "https://github.com/ifeelsam/sightline/releases", "hub"}

const (
	googleID = 0x18d1

	reqProtocol = 51
	reqString   = 52
	reqStart    = 53

	// transfer is what Android's accessory driver handles at once, both ways.
	transfer = 16 << 10

	answerIn  = 30 * time.Second
	leaveFor  = 10 * time.Minute
	pollEvery = time.Second
)

var errTimeout = &timeoutError{}

type timeoutError struct{}

func (*timeoutError) Error() string   { return "USB transfer timed out" }
func (*timeoutError) Timeout() bool   { return true }
func (*timeoutError) Temporary() bool { return true }

// iface is one USB interface of a device.
type iface struct {
	num                       int
	class, subclass, protocol byte
	name                      string
	in, out                   byte // bulk endpoints, 0 if none
	packet                    int  // largest packet of out
}

// info is what the system knows about a device without opening it.
type info struct {
	key             string // changes every time the device is plugged in or switches mode
	vendor, product int
	serial, model   string
	ifaces          []iface
}

func (d info) accessory() *iface {
	if d.vendor != googleID || d.product < 0x2d00 || d.product > 0x2d05 {
		return nil
	}
	for i, f := range d.ifaces {
		if f.class == 0xff && f.subclass == 0xff && f.protocol == 0 && f.in != 0 && f.out != 0 {
			return &d.ifaces[i]
		}
	}
	return nil
}

// switchable reports whether d looks like a phone without USB debugging. Those
// always offer file transfer (MTP), even when only charging. Phones with
// debugging on reach the hub through adb, which switching would interrupt.
func (d info) switchable() bool {
	mtp := false
	for _, f := range d.ifaces {
		if f.class == 0xff && f.subclass == 0x42 && f.protocol == 1 {
			return false // adb
		}
		if f.class == 6 && f.subclass == 1 && f.protocol == 1 || f.class == 0xff && strings.Contains(f.name, "MTP") {
			mtp = true
		}
	}
	return mtp
}

// port is an open device.
type port interface {
	control(in bool, req byte, value, index uint16, data []byte) (int, error)
	claim(num int) error
	bulk(ep byte, data []byte, timeout time.Duration) (int, error)
	Close() error
}

type system interface {
	list() ([]info, error)
	open(info) (port, error)
}

// Phone is a phone without USB debugging, for "sightline doctor".
type Phone struct {
	Model   string
	Allowed bool // this user may open it
}

func Phones() (out []Phone) {
	sys := native()
	if sys == nil {
		return nil
	}
	devs, _ := sys.list()
	for _, d := range devs {
		if d.accessory() == nil && !d.switchable() {
			continue
		}
		p, err := sys.open(d)
		if err == nil {
			p.Close()
		}
		out = append(out, Phone{d.model, !errors.Is(err, os.ErrPermission)})
	}
	return out
}

// Listener finds phones on USB and hands each connection to Handle.
type Listener struct {
	Log *slog.Logger
	// Handle runs one connection to the app and returns when it ends.
	Handle func(net.Conn)

	sys    system
	mu     sync.Mutex
	leave  map[string]time.Time // phones whose app did not answer, by serial
	warned bool
}

// Run watches for phones until ctx ends. It returns at once on systems
// without support; phones there use adb or Wi-Fi.
func (l *Listener) Run(ctx context.Context) {
	if l.sys == nil {
		l.sys = native()
	}
	if l.sys == nil {
		return
	}
	l.leave = map[string]time.Time{}
	seen := map[string]bool{}
	var wg sync.WaitGroup
	defer wg.Wait()
	// ponytail: asks the kernel once a second; netlink events if a second matters.
	for t := time.NewTicker(pollEvery); ; {
		devs, err := l.sys.list()
		if err != nil {
			l.Log.Info("USB without debugging is not available", "err", err)
			return
		}
		now := map[string]bool{}
		for _, d := range devs {
			now[d.key] = true
			if seen[d.key] || d.accessory() == nil && !d.switchable() {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				said := ""
				for {
					err := l.device(ctx, d)
					if err != nil && ctx.Err() == nil && err.Error() != said {
						said = err.Error()
						l.Log.Warn("USB phone", "model", d.model, "err", err)
					}
					// After a glitch on the cable, open the same phone again.
					if d.accessory() == nil || !l.wait(ctx) || !l.present(d.key) {
						return
					}
				}
			}()
		}
		seen = now
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func (l *Listener) wait(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(pollEvery):
		return true
	}
}

func (l *Listener) present(key string) bool {
	devs, _ := l.sys.list()
	return slices.ContainsFunc(devs, func(d info) bool { return d.key == key })
}

func (l *Listener) device(ctx context.Context, d info) error {
	acc := d.accessory()
	if acc == nil && l.left(d.serial) {
		return nil
	}
	p, err := l.open(ctx, d)
	if err != nil {
		return err
	}
	defer p.Close()
	if acc == nil {
		return start(p)
	}
	if err := p.claim(acc.num); err != nil {
		return fmt.Errorf("cannot use the USB connection: %w", err)
	}
	return l.serve(ctx, d, p, acc)
}

// open waits a moment for permission: udev sets it just after the device appears.
func (l *Listener) open(ctx context.Context, d info) (port, error) {
	for try := 0; ; try++ {
		p, err := l.sys.open(d)
		if err == nil || try == 3 || !errors.Is(err, os.ErrPermission) {
			if errors.Is(err, os.ErrPermission) {
				l.mu.Lock()
				defer l.mu.Unlock()
				if l.warned {
					return nil, err
				}
				l.warned = true
				return nil, errors.New(`not allowed to use this phone's USB port. To allow it, run: sightline usb-rule | sudo sh`)
			}
			return p, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (l *Listener) left(serial string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return time.Now().Before(l.leave[serial])
}

// start asks the phone to become our accessory. It then disconnects and comes
// back with Google's accessory id.
func start(p port) error {
	v := make([]byte, 2)
	n, err := p.control(true, reqProtocol, 0, 0, v)
	if err != nil || n < 2 || binary.LittleEndian.Uint16(v) < 1 {
		return nil // a camera or music player, not a phone
	}
	for i, s := range identity {
		if _, err := p.control(false, reqString, 0, uint16(i), append([]byte(s), 0)); err != nil {
			return fmt.Errorf("the phone refused the connection: %w", err)
		}
	}
	if _, err := p.control(false, reqStart, 0, 0, nil); err != nil {
		return fmt.Errorf("the phone refused the connection: %w", err)
	}
	return nil
}

// serve runs one connection after the other on the same cable: USB has no
// "connect", so each begins with the app's HELLO.
func (l *Listener) serve(ctx context.Context, d info, p port, f *iface) error {
	began := time.Now()
	answered := false
	var next []byte
	for ctx.Err() == nil {
		c := &conn{p: p, f: f, name: d.serial}
		first, err := next, error(nil)
		if first == nil {
			first, err = c.waitHello(ctx, func() {
				if !answered && time.Since(began) > answerIn {
					answered = true // say it once
					l.mu.Lock()
					l.leave[d.serial] = time.Now().Add(leaveFor)
					l.mu.Unlock()
					l.Log.Warn("a phone is plugged in, but the Sightline app on it does not answer. Install or open the app. For file transfer instead, unplug the phone and plug it in again", "model", d.model)
				}
			})
		}
		if err != nil {
			if errors.Is(err, os.ErrClosed) || ctx.Err() != nil {
				return nil // unplugged
			}
			return err
		}
		answered = true
		l.mu.Lock()
		delete(l.leave, d.serial)
		l.mu.Unlock()
		c.rest = first
		stop := context.AfterFunc(ctx, func() { c.Close() })
		l.Handle(c)
		stop()
		c.Close()
		c.wait()
		next = c.next
	}
	return nil
}

// conn is one connection of the app over the accessory endpoints. Any error
// ends it: after half a write the other side could not follow any more.
type conn struct {
	p    port
	f    *iface
	name string

	rmu  sync.Mutex
	rest []byte
	buf  []byte
	next []byte // the HELLO of a new connection, which ends this one
	wmu  sync.Mutex

	mu     sync.Mutex
	rd, wd time.Time
	closed bool
	failed error
}

func (c *conn) state(read bool) (time.Duration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, net.ErrClosed
	}
	if c.failed != nil {
		return 0, c.failed
	}
	d := c.wd
	if read {
		d = c.rd
	}
	if d.IsZero() {
		return 5 * time.Second, nil
	}
	left := time.Until(d)
	if left <= 0 {
		return 0, errTimeout
	}
	return max(left, time.Millisecond), nil // 0 means forever to the kernel
}

func (c *conn) fail(err error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failed == nil {
		c.failed = err
	}
	return err
}

func (c *conn) Read(b []byte) (int, error) {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	for len(c.rest) == 0 {
		timeout, err := c.state(true)
		if err != nil {
			return 0, err
		}
		if c.buf == nil {
			c.buf = make([]byte, transfer)
		}
		n, err := c.p.bulk(c.f.in, c.buf, timeout)
		if errors.Is(err, errTimeout) {
			continue // the deadline decides; nothing was lost
		}
		if err != nil {
			return 0, c.fail(err)
		}
		if isStart(c.buf[:n], wire.THello) {
			c.next = bytes.Clone(c.buf[:n])
			return 0, c.fail(io.EOF)
		}
		c.rest = c.buf[:n] // may be empty: the end of a transfer of exactly full packets
	}
	n := copy(b, c.rest)
	c.rest = c.rest[n:]
	return n, nil
}

func (c *conn) Write(b []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	done := 0
	for done < len(b) {
		timeout, err := c.state(false)
		if err != nil {
			return done, err
		}
		part := b[done:min(done+transfer, len(b))]
		// The phone hands data over when a transfer ends, which only a packet
		// that is not full marks.
		if len(part)%c.f.packet == 0 {
			part = part[:len(part)-1]
		}
		n, err := c.p.bulk(c.f.out, part, timeout)
		done += n
		if err != nil {
			return done, c.fail(err)
		}
		if n < len(part) {
			return done, c.fail(io.ErrShortWrite)
		}
	}
	return done, nil
}

// waitHello skips what is left of an earlier connection until a transfer
// starts with a HELLO, which it returns. idle runs about twice a second.
func (c *conn) waitHello(ctx context.Context, idle func()) ([]byte, error) {
	buf := make([]byte, transfer)
	ping := []byte{wire.TPing, 0, 0, 0, 0, 0, 0, 16, 16 + 7: 0}
	last := time.Time{}
	for ctx.Err() == nil {
		if time.Since(last) > 500*time.Millisecond {
			last = time.Now()
			idle()
			// An app still reading for a connection that is gone only notices when
			// something arrives. Nobody there is fine.
			if _, err := c.p.bulk(c.f.out, ping, 100*time.Millisecond); err != nil && !errors.Is(err, errTimeout) {
				return nil, err
			}
		}
		n, err := c.p.bulk(c.f.in, buf, 500*time.Millisecond)
		if err != nil && !errors.Is(err, errTimeout) {
			return nil, err
		}
		if err == nil && isStart(buf[:n], wire.THello) {
			return bytes.Clone(buf[:n]), nil
		}
	}
	return nil, ctx.Err()
}

// isStart reports whether b begins with a JSON message of type t.
func isStart(b []byte, t byte) bool {
	return len(b) > 8 && b[0] == t && b[1] == 0 && b[2] == 0 && b[3] == 0 && binary.BigEndian.Uint32(b[4:]) < 64<<10 && b[8] == '{'
}

func (c *conn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	return nil
}

// wait returns when no transfer is running any more; each has a time limit.
func (c *conn) wait() {
	c.rmu.Lock()
	c.wmu.Lock()
	c.wmu.Unlock()
	c.rmu.Unlock()
}

func (c *conn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rd = t
	return nil
}

func (c *conn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wd = t
	return nil
}

func (c *conn) SetDeadline(t time.Time) error {
	c.SetReadDeadline(t)
	return c.SetWriteDeadline(t)
}

type addr string

func (addr) Network() string  { return "usb" }
func (a addr) String() string { return "usb:" + string(a) }

func (c *conn) LocalAddr() net.Addr  { return addr("hub") }
func (c *conn) RemoteAddr() net.Addr { return addr(c.name) }
