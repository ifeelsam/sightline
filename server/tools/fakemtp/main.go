//go:build linux

// fakemtp gives an Android emulator's virtual USB port the file transfer (MTP)
// interface that phones have, so the hub recognises it as a phone. Used by
// android/scripts/usb-emulator.sh. The argument is a mounted FunctionFS folder.
package main

import (
	"encoding/binary"
	"log"
	"os"
	"path/filepath"
	"time"
)

func main() {
	f, err := os.OpenFile(filepath.Join(os.Args[1], "ep0"), os.O_RDWR, 0)
	if err != nil {
		log.Fatal(err)
	}
	le := binary.LittleEndian
	speed := func(packet uint16) []byte { // one interface with two bulk endpoints
		p := le.AppendUint16(nil, packet)
		return []byte{9, 4, 0, 0, 2, 6, 1, 1, 1, 7, 5, 0x81, 2, p[0], p[1], 0, 7, 5, 0x02, 2, p[0], p[1], 0}
	}
	block := func(magic uint32, rest []byte) {
		b := le.AppendUint32(nil, magic)
		b = le.AppendUint32(b, uint32(8+len(rest)))
		if _, err := f.Write(append(b, rest...)); err != nil {
			log.Fatal(err)
		}
	}
	// linux/usb/functionfs.h: descriptors for full and high speed, then strings.
	d := le.AppendUint32(nil, 3)
	d = le.AppendUint32(le.AppendUint32(d, 3), 3)
	block(3, append(append(d, speed(64)...), speed(512)...))
	s := le.AppendUint32(le.AppendUint32(nil, 1), 1)
	block(2, append(le.AppendUint16(s, 0x409), "MTP\x00"...))
	for { // the interface exists as long as this runs
		time.Sleep(time.Hour)
	}
}
