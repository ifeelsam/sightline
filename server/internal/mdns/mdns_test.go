package mdns

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
)

var svc = Service{Instance: "home.lab", Type: "_sightline._tcp", Host: "sightline-1a2b", Port: 7701, TXT: []string{"id=1a2b"}}

func query(name string, typ, class uint16) []byte {
	b := []byte{0, 7, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0}
	b = append(b, encodeName(name)...)
	return binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(b, typ), class)
}

func TestAnswers(t *testing.T) {
	recs := svc.records([]net.IP{net.IPv4(192, 168, 1, 5)})
	for _, tc := range []struct {
		name            string
		q               []byte
		legacy          bool
		answers, extras uint16
		unicast         bool
	}{
		{"browse", query("_Sightline._tcp.local", typePTR, 1), false, 1, 3, false},
		{"browse, unicast reply", query("_sightline._tcp.local", typePTR, 1|topBit), false, 1, 3, true},
		{"browse from a plain DNS client", query("_sightline._tcp.local", typePTR, 1), true, 1, 3, true},
		{"resolve", query(`home\.lab._sightline._tcp.local`, typeSRV, 1), false, 1, 3, false},
		{"everything about us", query(`home\.lab._sightline._tcp.local`, typeANY, 1), false, 2, 2, false},
		{"address", query("sightline-1a2b.local", typeA, 1), false, 1, 3, false},
	} {
		m, unicast := answer(tc.q, recs, tc.legacy)
		if m == nil {
			t.Errorf("%s: no answer", tc.name)
			continue
		}
		an, ar := binary.BigEndian.Uint16(m[6:]), binary.BigEndian.Uint16(m[10:])
		if an != tc.answers || ar != tc.extras || unicast != tc.unicast {
			t.Errorf("%s: %d answers, %d extras, unicast %v", tc.name, an, ar, unicast)
		}
		if gotID := binary.BigEndian.Uint16(m); (gotID == 7) != tc.legacy {
			t.Errorf("%s: id %d", tc.name, gotID)
		}
		if !bytes.Contains(m, []byte("\x08home.lab\x0a_sightline")) {
			t.Errorf("%s: instance name is not one label", tc.name)
		}
	}
	response := query("_sightline._tcp.local", typePTR, 1)
	response[2] = 0x84
	for name, q := range map[string][]byte{"other service": query("_ipp._tcp.local", typePTR, 1), "a response": response} {
		if m, _ := answer(q, recs, false); m != nil {
			t.Errorf("answered %s", name)
		}
	}
}

func TestMalformedQueries(t *testing.T) {
	recs := svc.records(nil)
	loop := []byte{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0xc0, 12, 0, 12, 0, 1}
	good := query("_sightline._tcp.local", typePTR, 1)
	answer(loop, recs, false) // a name that points at itself must not hang
	for i := range good {
		answer(good[:i], recs, false) // nor may a cut-off one panic
	}
}

func TestAnswersOnlyItsOwnNetwork(t *testing.T) {
	docker := []*net.IPNet{{IP: net.IPv4(172, 19, 0, 1).To4(), Mask: net.CIDRMask(16, 32)}}
	wifi := []*net.IPNet{{IP: net.IPv4(192, 168, 1, 10).To4(), Mask: net.CIDRMask(24, 32)}}
	phone := net.IPv4(192, 168, 1, 77)
	if onLink(phone, docker) || !onLink(phone, wifi) {
		t.Error("a phone on Wi-Fi must hear only the Wi-Fi address")
	}
}
