package rtsp

import (
	"encoding/binary"
)

// maxPayload keeps RTP packets small enough that a server which forwards them
// unchanged to UDP readers does not cause IP fragmentation.
const maxPayload = 1200

// packetizer turns access units into RTP packets (RFC 6184 / RFC 7798).
type packetizer struct {
	codec       string
	payloadType uint8
	ssrc        uint32
	seq         uint16
	packets     uint32
	octets      uint32
}

func (p *packetizer) header(marker bool, ts uint32) []byte {
	h := make([]byte, 12, 12+maxPayload+3)
	h[0] = 0x80 // version 2
	h[1] = p.payloadType
	if marker {
		h[1] |= 0x80
	}
	binary.BigEndian.PutUint16(h[2:], p.seq)
	binary.BigEndian.PutUint32(h[4:], ts)
	binary.BigEndian.PutUint32(h[8:], p.ssrc)
	p.seq++
	return h
}

// packetize returns the RTP packets for one access unit. The marker bit is set
// on the last packet of the access unit.
func (p *packetizer) packetize(nalus [][]byte, ts uint32) [][]byte {
	var out [][]byte
	for i, n := range nalus {
		last := i == len(nalus)-1
		if len(n) <= maxPayload {
			out = append(out, append(p.header(last, ts), n...))
			continue
		}
		if p.codec == "h265" {
			out = p.fragmentH265(out, n, ts, last)
		} else {
			out = p.fragmentH264(out, n, ts, last)
		}
	}
	for _, pkt := range out {
		p.packets++
		p.octets += uint32(len(pkt) - 12)
	}
	return out
}

// fragmentH264 splits a NAL unit into FU-A packets.
func (p *packetizer) fragmentH264(out [][]byte, n []byte, ts uint32, lastNALU bool) [][]byte {
	indicator := n[0]&0xe0 | 28
	typ := n[0] & 0x1f
	data := n[1:]
	first := true
	for len(data) > 0 {
		chunk := min(len(data), maxPayload-2)
		end := chunk == len(data)
		fu := typ
		if first {
			fu |= 0x80
		}
		if end {
			fu |= 0x40
		}
		pkt := append(p.header(end && lastNALU, ts), indicator, fu)
		out = append(out, append(pkt, data[:chunk]...))
		data = data[chunk:]
		first = false
	}
	return out
}

// fragmentH265 splits a NAL unit into FU packets (type 49).
func (p *packetizer) fragmentH265(out [][]byte, n []byte, ts uint32, lastNALU bool) [][]byte {
	typ := (n[0] >> 1) & 0x3f
	h0 := n[0]&0x81 | 49<<1
	h1 := n[1]
	data := n[2:]
	first := true
	for len(data) > 0 {
		chunk := min(len(data), maxPayload-3)
		end := chunk == len(data)
		fu := typ
		if first {
			fu |= 0x80
		}
		if end {
			fu |= 0x40
		}
		pkt := append(p.header(end && lastNALU, ts), h0, h1, fu)
		out = append(out, append(pkt, data[:chunk]...))
		data = data[chunk:]
		first = false
	}
	return out
}
