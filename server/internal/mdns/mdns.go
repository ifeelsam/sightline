// Package mdns advertises the hub on the local network (DNS-SD over multicast
// DNS, RFC 6762/6763), so the phone app finds it with no typing. It only
// answers; it never browses. IPv4 only: every phone on a home Wi-Fi has it.
package mdns

import (
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"net"
	"slices"
	"strings"
	"time"
)

const (
	typeA   = 1
	typePTR = 12
	typeTXT = 16
	typeSRV = 33
	typeANY = 255

	classIN    = 1
	topBit     = 0x8000 // question: unicast reply wanted; record: flush the cache
	defaultTTL = 120
)

var group = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}

// Service is what to advertise.
type Service struct {
	Instance string // shown to people, unique on the network
	Type     string // "_sightline._tcp"
	Host     string // "sightline-1a2b" (without .local)
	Port     int
	TXT      []string // "key=value"
}

type record struct {
	name   string
	typ    uint16
	unique bool // only we have this name (sets the cache-flush bit)
	data   []byte
}

func (s Service) records(ips []net.IP) []record {
	typ := s.Type + ".local"
	inst, host := escape(s.Instance)+"."+typ, s.Host+".local"
	srv := binary.BigEndian.AppendUint16(make([]byte, 4), uint16(s.Port))
	var txt []byte
	for _, kv := range s.TXT {
		kv = kv[:min(len(kv), 255)]
		txt = append(append(txt, byte(len(kv))), kv...)
	}
	out := []record{
		{name: "_services._dns-sd._udp.local", typ: typePTR, data: encodeName(typ)},
		{name: typ, typ: typePTR, data: encodeName(inst)},
		{name: inst, typ: typeSRV, unique: true, data: append(srv, encodeName(host)...)},
		{name: inst, typ: typeTXT, unique: true, data: txt},
	}
	for _, ip := range ips {
		out = append(out, record{name: host, typ: typeA, unique: true, data: ip.To4()})
	}
	return out
}

// escape protects dots in an instance name, which is a single DNS label.
func escape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `.`, `\.`).Replace(s[:min(len(s), 63)])
}

func encodeName(name string) []byte {
	var out, label []byte
	flush := func() {
		if len(label) > 0 {
			label = label[:min(len(label), 63)]
			out = append(append(out, byte(len(label))), label...)
			label = nil
		}
	}
	for i := 0; i < len(name); i++ {
		switch {
		case name[i] == '\\' && i+1 < len(name):
			i++
			label = append(label, name[i])
		case name[i] == '.':
			flush()
		default:
			label = append(label, name[i])
		}
	}
	flush()
	return append(out, 0)
}

var errBad = errors.New("malformed DNS message")

// decodeName reads a possibly compressed name and returns the offset after it.
func decodeName(m []byte, at int) (string, int, error) {
	var labels []string
	end := -1
	for hops := 0; ; {
		if at >= len(m) {
			return "", 0, errBad
		}
		n := int(m[at])
		switch {
		case n == 0:
			if end < 0 {
				end = at + 1
			}
			return strings.Join(labels, "."), end, nil
		case n&0xc0 == 0xc0:
			if hops++; at+1 >= len(m) || hops > 16 {
				return "", 0, errBad
			}
			if end < 0 {
				end = at + 2
			}
			at = (n&0x3f)<<8 | int(m[at+1])
		case n > 63 || at+1+n > len(m) || len(labels) > 32:
			return "", 0, errBad
		default:
			labels = append(labels, escape(string(m[at+1:at+1+n])))
			at += 1 + n
		}
	}
}

type question struct {
	name    string
	typ     uint16
	unicast bool
}

// parseQuery returns the id and questions of a query (none for responses).
func parseQuery(m []byte) (id uint16, qs []question, err error) {
	if len(m) < 12 {
		return 0, nil, errBad
	}
	id = binary.BigEndian.Uint16(m)
	if m[2]&0x80 != 0 {
		return id, nil, nil
	}
	at := 12
	for range binary.BigEndian.Uint16(m[4:]) {
		name, next, err := decodeName(m, at)
		if err != nil || next+4 > len(m) {
			return id, nil, errBad
		}
		class := binary.BigEndian.Uint16(m[next+2:])
		qs = append(qs, question{name, binary.BigEndian.Uint16(m[next:]), class&topBit != 0})
		at = next + 4
	}
	return id, qs, nil
}

func message(id uint16, qs []question, answers, extra []record, ttl uint32, legacy bool) []byte {
	b := binary.BigEndian.AppendUint16(nil, id)
	b = binary.BigEndian.AppendUint16(b, 0x8400) // authoritative response
	for _, n := range []int{len(qs), len(answers), 0, len(extra)} {
		b = binary.BigEndian.AppendUint16(b, uint16(n))
	}
	for _, q := range qs {
		b = append(b, encodeName(q.name)...)
		b = binary.BigEndian.AppendUint16(b, q.typ)
		b = binary.BigEndian.AppendUint16(b, classIN)
	}
	for _, r := range append(answers[:len(answers):len(answers)], extra...) {
		class := uint16(classIN)
		if r.unique && !legacy {
			class |= topBit
		}
		b = append(b, encodeName(r.name)...)
		b = binary.BigEndian.AppendUint16(b, r.typ)
		b = binary.BigEndian.AppendUint16(b, class)
		b = binary.BigEndian.AppendUint32(b, ttl)
		b = binary.BigEndian.AppendUint16(b, uint16(len(r.data)))
		b = append(b, r.data...)
	}
	return b
}

// answer builds the reply to a query, or nil if it is not about us. legacy is
// for plain DNS clients (not on port 5353), which need their question echoed.
func answer(query []byte, recs []record, legacy bool) (reply []byte, unicast bool) {
	id, qs, err := parseQuery(query)
	if err != nil {
		return nil, false
	}
	picked := make([]bool, len(recs))
	var answers, extra []record
	unicast = true
	for _, q := range qs {
		for i, r := range recs {
			if !picked[i] && strings.EqualFold(q.name, r.name) && (q.typ == r.typ || q.typ == typeANY) {
				picked[i] = true
				answers = append(answers, r)
				unicast = unicast && q.unicast
			}
		}
	}
	if len(answers) == 0 {
		return nil, false
	}
	for i, r := range recs[1:] { // everything the client will ask next
		if !picked[i+1] {
			extra = append(extra, r)
		}
	}
	if legacy {
		return message(id, qs, answers, extra, 10, true), true
	}
	return message(0, nil, answers, extra, defaultTTL, false), unicast
}

// Advertise answers queries on every network interface until ctx ends, then
// says goodbye. Interfaces that appear later are picked up.
func Advertise(ctx context.Context, s Service, log *slog.Logger) {
	type iface struct {
		conn *net.UDPConn
		ips  string
	}
	active := map[string]iface{}
	stop := func(name string) {
		active[name].conn.Close()
		delete(active, name)
	}
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		seen := map[string]bool{}
		ifs, _ := net.Interfaces()
		for _, ifi := range ifs {
			nets := ipv4s(ifi)
			if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 || ifi.Flags&net.FlagLoopback != 0 || len(nets) == 0 {
				continue
			}
			seen[ifi.Name] = true
			key := nets[0].String()
			if a, ok := active[ifi.Name]; ok {
				if a.ips == key {
					continue
				}
				stop(ifi.Name) // the address changed
			}
			conn, err := net.ListenMulticastUDP("udp4", &ifi, group)
			if err != nil {
				log.Debug("cannot advertise on this network", "interface", ifi.Name, "err", err)
				continue
			}
			active[ifi.Name] = iface{conn, key}
			var ips []net.IP
			for _, n := range nets {
				ips = append(ips, n.IP)
			}
			go serve(conn, s.records(ips), nets)
		}
		for name := range active {
			if !seen[name] {
				stop(name)
			}
		}
		select {
		case <-ctx.Done():
			for name, a := range active {
				a.conn.WriteToUDP(message(0, nil, s.records(nil)[1:], nil, 0, false), group)
				stop(name)
			}
			return
		case <-t.C:
		}
	}
}

func ipv4s(ifi net.Interface) []*net.IPNet {
	addrs, _ := ifi.Addrs()
	var out []*net.IPNet
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
			out = append(out, &net.IPNet{IP: n.IP.To4(), Mask: n.Mask})
		}
	}
	return out
}

// onLink reports whether ip is on one of the networks. Linux hands a query to
// the sockets of every interface; without this check the one for Docker's
// network would tell a phone on Wi-Fi to use an address it cannot reach.
func onLink(ip net.IP, nets []*net.IPNet) bool {
	return slices.ContainsFunc(nets, func(n *net.IPNet) bool { return n.Contains(ip) })
}

func serve(conn *net.UDPConn, recs []record, nets []*net.IPNet) {
	hello := message(0, nil, recs[1:], nil, defaultTTL, false)
	conn.WriteToUDP(hello, group)
	again := time.AfterFunc(time.Second, func() { conn.WriteToUDP(hello, group) })
	defer again.Stop()
	buf := make([]byte, 9000)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if !onLink(from.IP, nets) {
			continue
		}
		legacy := from.Port != group.Port
		if reply, unicast := answer(buf[:n], recs, legacy); reply != nil {
			to := group
			if unicast {
				to = from
			}
			conn.WriteToUDP(reply, to)
		}
	}
}
