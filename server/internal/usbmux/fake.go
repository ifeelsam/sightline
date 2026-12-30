package usbmux

import (
	"fmt"
	"io"
	"net"
)

// Fake answers like usbmuxd with one iPhone on a cable whose ports are those of
// app's host: for tests, and for the app in the iPhone simulator.
func Fake(ln net.Listener, app string) error {
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go fakeClient(c, app)
	}
}

func fakeClient(c net.Conn, app string) {
	defer c.Close()
	m, err := readMessage(c)
	if err != nil {
		return
	}
	device := func(id int, how string) string {
		return fmt.Sprintf("<dict><key>DeviceID</key><integer>%d</integer><key>MessageType</key><string>Attached</string>"+
			"<key>Properties</key><dict><key>ConnectionType</key><string>%s</string><key>SerialNumber</key><string>FAKE%d</string></dict></dict>", id, how, id)
	}
	result := func(n int) {
		writeMessage(c, fmt.Sprintf("<key>MessageType</key><string>Result</string><key>Number</key><integer>%d</integer>", n))
	}
	switch m["MessageType"] {
	case "ListDevices":
		writeMessage(c, "<key>DeviceList</key><array>"+device(3, "USB")+device(4, "Network")+"</array>")
	case "Connect":
		if m["DeviceID"] != 3 {
			result(2)
			return
		}
		if m["PortNumber"] != AppPort&0xff<<8|AppPort>>8 {
			result(3)
			return
		}
		phone, err := net.Dial("tcp", app)
		if err != nil {
			result(3)
			return
		}
		defer phone.Close()
		result(0)
		go func() { io.Copy(phone, c); phone.Close() }()
		io.Copy(c, phone)
	}
}
