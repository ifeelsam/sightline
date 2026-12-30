package adb

import "testing"

func TestParseDevices(t *testing.T) {
	out := `List of devices attached
R58M123ABC             device usb:1-1 product:beyond1 model:SM_G973F device:beyond1 transport_id:1
192.168.1.20:37123     device product:beyond1 model:SM_G973F device:beyond1 transport_id:2
adb-R58M123ABC-AbCdEf._adb-tls-connect._tcp device product:beyond1 model:SM_G973F transport_id:3
0123456789ABCDEF       no permissions; see [http://developer.android.com/tools/device.html]
emulator-5554          offline
`
	d := ParseDevices(out)
	if len(d) != 5 {
		t.Fatalf("got %d devices", len(d))
	}
	want := []struct{ transport, state string }{
		{USB, "device"}, {Wireless, "device"}, {Wireless, "device"}, {USB, "no permissions"}, {Other, "offline"},
	}
	for i, w := range want {
		if d[i].Transport() != w.transport || d[i].State != w.state {
			t.Errorf("device %d: %s/%s, want %s/%s", i, d[i].Transport(), d[i].State, w.transport, w.state)
		}
	}
	if d[0].Model != "SM G973F" {
		t.Errorf("model %q", d[0].Model)
	}
}

func TestParseMDNS(t *testing.T) {
	out := `List of discovered mdns services
adb-R58M123ABC-AbCdEf	_adb-tls-connect._tcp	192.168.1.20:37123
adb-R58M123ABC-AbCdEf	_adb-tls-pairing._tcp	192.168.1.20:41000
adb-9B-XYZ-q1w2e3	_adb-tls-connect._tcp	192.168.1.30:40001
`
	s := ParseMDNS(out)
	if len(s) != 2 {
		t.Fatalf("got %d services", len(s))
	}
	if s[0].HardwareSerial() != "R58M123ABC" || s[0].Address != "192.168.1.20:37123" {
		t.Errorf("service 0: %+v", s[0])
	}
	if s[1].HardwareSerial() != "9B-XYZ" {
		t.Errorf("serial with dash: %q", s[1].HardwareSerial())
	}
}
