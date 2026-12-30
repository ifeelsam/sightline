package aoa

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// usbfs talks to USB devices through the kernel's /dev/bus/usb files.
type usbfs struct{ sys, dev string }

func native() system { return usbfs{"/sys/bus/usb/devices", "/dev/bus/usb"} }

func (u usbfs) list() ([]info, error) {
	entries, err := os.ReadDir(u.sys)
	if err != nil {
		return nil, err
	}
	var out []info
	for _, e := range entries {
		dir := filepath.Join(u.sys, e.Name())
		if strings.Contains(e.Name(), ":") || attr(dir, "bDeviceClass") == "09" {
			continue // an interface or a hub
		}
		bus, dev := number(dir, "busnum", 10), number(dir, "devnum", 10)
		if dev == 0 {
			continue
		}
		d := info{key: fmt.Sprintf("%03d/%03d", bus, dev), vendor: number(dir, "idVendor", 16), product: number(dir, "idProduct", 16),
			serial: attr(dir, "serial"), model: attr(dir, "product")}
		if d.serial == "" {
			d.serial = e.Name() // the socket it is plugged into
		}
		subs, _ := filepath.Glob(filepath.Join(dir, e.Name()+":*"))
		for _, s := range subs {
			f := iface{num: number(s, "bInterfaceNumber", 16), name: attr(s, "interface"), class: byte(number(s, "bInterfaceClass", 16)),
				subclass: byte(number(s, "bInterfaceSubClass", 16)), protocol: byte(number(s, "bInterfaceProtocol", 16))}
			eps, _ := filepath.Glob(filepath.Join(s, "ep_*"))
			for _, ep := range eps {
				if attr(ep, "type") != "Bulk" {
					continue
				}
				a := byte(number(ep, "bEndpointAddress", 16))
				if a&0x80 != 0 {
					f.in = a
				} else {
					f.out = a
					f.packet = number(ep, "wMaxPacketSize", 16) & 0x7ff
				}
			}
			if f.packet == 0 {
				f.out = 0
			}
			d.ifaces = append(d.ifaces, f)
		}
		out = append(out, d)
	}
	return out, nil
}

func attr(dir, name string) string {
	b, _ := os.ReadFile(filepath.Join(dir, name))
	return strings.TrimSpace(string(b))
}

func number(dir, name string, base int) int {
	n, _ := strconv.ParseInt(attr(dir, name), base, 32)
	return int(n)
}

func (u usbfs) open(d info) (port, error) {
	f, err := os.OpenFile(filepath.Join(u.dev, d.key), os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	rc, err := f.SyscallConn()
	if err != nil {
		f.Close()
		return nil, err
	}
	dev := &usbDevice{f: f, rc: rc, pending: map[uintptr]*request{}}
	go dev.reap()
	return dev, nil
}

// usbDevice queues transfers with the kernel and collects them as they finish.
// A transfer that is cancelled still delivers what had arrived.
type usbDevice struct {
	f       *os.File
	rc      syscall.RawConn
	mu      sync.Mutex
	pending map[uintptr]*request
	gone    error
}

type request struct {
	urb  urb
	data []byte // kept alive while the kernel may write to it
	done chan struct{}
}

// From linux/usbdevice_fs.h.
type ctrlTransfer struct {
	requestType, request uint8
	value, index, length uint16
	timeout              uint32
	data                 unsafe.Pointer
}

type urb struct {
	kind, endpoint            uint8
	status                    int32
	flags                     uint32
	buffer                    unsafe.Pointer
	length, actual            int32
	startFrame, packets, errs int32
	signal                    uint32
	context                   uintptr
}

const bulkURB = 3

func ioc(dir, nr, size uintptr) uintptr { return dir<<30 | size<<16 | 'U'<<8 | nr }

var (
	ioControl = ioc(3, 0, unsafe.Sizeof(ctrlTransfer{}))
	ioSubmit  = ioc(2, 10, unsafe.Sizeof(urb{}))
	ioDiscard = ioc(0, 11, 0)
	ioReap    = ioc(1, 13, unsafe.Sizeof(uintptr(0)))
	ioClaim   = ioc(2, 15, 4)
)

func (u *usbDevice) ioctl(req uintptr, arg unsafe.Pointer) (n int, err error) {
	if cerr := u.rc.Control(func(fd uintptr) { n, err = ioctl(fd, req, arg) }); cerr != nil {
		return 0, os.ErrClosed
	}
	return n, err
}

func ioctl(fd, req uintptr, arg unsafe.Pointer) (int, error) {
	for {
		n, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
		if e == syscall.EINTR && req != ioControl {
			continue
		}
		return int(n), usbError(e)
	}
}

func usbError(e syscall.Errno) error {
	switch e {
	case 0:
		return nil
	case syscall.ETIMEDOUT:
		return errTimeout
	case syscall.ENODEV, syscall.ESHUTDOWN, syscall.EPROTO, syscall.EILSEQ, syscall.ETIME: // the last three: mid-transfer
		return fmt.Errorf("unplugged: %w", os.ErrClosed)
	}
	return e
}

func (u *usbDevice) control(in bool, req byte, value, index uint16, data []byte) (int, error) {
	t := ctrlTransfer{requestType: 0x40, request: req, value: value, index: index, length: uint16(len(data)), timeout: 1000}
	if in {
		t.requestType |= 0x80
	}
	if len(data) > 0 {
		t.data = unsafe.Pointer(&data[0])
	}
	n, err := u.ioctl(ioControl, unsafe.Pointer(&t))
	runtime.KeepAlive(data)
	return n, err
}

func (u *usbDevice) claim(num int) error {
	n := uint32(num)
	_, err := u.ioctl(ioClaim, unsafe.Pointer(&n))
	if errors.Is(err, syscall.EBUSY) {
		return errors.New("another program is using it")
	}
	return err
}

func (u *usbDevice) bulk(ep byte, data []byte, timeout time.Duration) (int, error) {
	r := &request{data: data, done: make(chan struct{})}
	r.urb = urb{kind: bulkURB, endpoint: ep, buffer: unsafe.Pointer(&data[0]), length: int32(len(data))}
	id := uintptr(unsafe.Pointer(&r.urb))
	u.mu.Lock()
	if u.gone != nil {
		u.mu.Unlock()
		return 0, u.gone
	}
	u.pending[id] = r
	_, err := u.ioctl(ioSubmit, unsafe.Pointer(&r.urb))
	if err != nil {
		delete(u.pending, id)
	}
	u.mu.Unlock()
	if err != nil {
		return 0, err
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-r.done:
	case <-t.C:
		u.ioctl(ioDiscard, unsafe.Pointer(&r.urb)) // it finishes now, one way or the other
		<-r.done
	}
	u.mu.Lock()
	gone := u.gone
	u.mu.Unlock()
	n, status := int(r.urb.actual), syscall.Errno(-r.urb.status)
	switch {
	case status == 0 && gone != nil && n == 0:
		return 0, gone // never finished
	case status == syscall.ENOENT || status == syscall.ECONNRESET: // cancelled
		if n > 0 && ep&0x80 != 0 {
			return n, nil
		}
		return n, errTimeout
	}
	return n, usbError(status)
}

// reap hands finished transfers to whoever waits for them, until the device goes away.
func (u *usbDevice) reap() {
	var end error
	err := u.rc.Write(func(fd uintptr) bool { // the kernel reports "writable" when something has finished
		for {
			var id uintptr
			_, err := ioctl(fd, ioReap, unsafe.Pointer(&id))
			if err == syscall.EAGAIN {
				return false
			}
			if err != nil {
				end = err
				return true
			}
			u.mu.Lock()
			if r := u.pending[id]; r != nil {
				delete(u.pending, id)
				close(r.done)
			}
			u.mu.Unlock()
		}
	})
	if end == nil {
		end = err
	}
	if end == nil || !errors.Is(end, os.ErrClosed) {
		end = fmt.Errorf("%v: %w", end, os.ErrClosed)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.gone = end
	for id, r := range u.pending {
		delete(u.pending, id)
		close(r.done)
	}
}

// Close must not run while a transfer is waiting.
func (u *usbDevice) Close() error { return u.f.Close() }
