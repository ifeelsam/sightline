// Package h26x has the few H.264/H.265 bitstream helpers the relay needs:
// splitting Annex-B buffers into NAL units and classifying them. Payloads are
// never decoded or modified, so the published stream is bit-exact.
package h26x

// SplitAnnexB returns the NAL units of an Annex-B buffer (start codes removed).
// Slices alias buf.
func SplitAnnexB(buf []byte) [][]byte {
	var nalus [][]byte
	start := -1
	i := 0
	for i+2 < len(buf) {
		if buf[i] == 0 && buf[i+1] == 0 && buf[i+2] == 1 {
			if start >= 0 {
				nalus = appendNALU(nalus, buf[start:i])
			}
			i += 3
			start = i
			continue
		}
		i++
	}
	if start >= 0 {
		nalus = appendNALU(nalus, buf[start:])
	} else if len(buf) > 0 {
		// No start code: treat the whole buffer as one NAL unit.
		nalus = appendNALU(nalus, buf)
	}
	return nalus
}

// appendNALU trims the trailing zero bytes that belong to the next 4-byte
// start code (or are trailing_zero_8bits) and drops empty units.
func appendNALU(nalus [][]byte, n []byte) [][]byte {
	for len(n) > 0 && n[len(n)-1] == 0 {
		n = n[:len(n)-1]
	}
	if len(n) > 0 {
		nalus = append(nalus, n)
	}
	return nalus
}

// H.264 NAL unit types.
const (
	H264IDR = 5
	H264SPS = 7
	H264PPS = 8
	H264AUD = 9
)

// H.265 NAL unit types.
const (
	H265VPS = 32
	H265SPS = 33
	H265PPS = 34
	H265AUD = 35
)

func H264Type(n []byte) int { return int(n[0] & 0x1f) }
func H265Type(n []byte) int { return int(n[0]>>1) & 0x3f }

// ParamSets holds codec parameter sets (VPS only for H.265).
type ParamSets struct {
	VPS, SPS, PPS []byte
}

func (p ParamSets) Complete(codec string) bool {
	if codec == "h265" {
		return p.VPS != nil && p.SPS != nil && p.PPS != nil
	}
	return p.SPS != nil && p.PPS != nil
}

func (p ParamSets) Equal(o ParamSets) bool {
	return string(p.VPS) == string(o.VPS) && string(p.SPS) == string(o.SPS) && string(p.PPS) == string(o.PPS)
}

// Extract updates p with any parameter sets found in nalus.
func (p *ParamSets) Extract(codec string, nalus [][]byte) {
	for _, n := range nalus {
		cp := append([]byte(nil), n...)
		if codec == "h265" {
			switch H265Type(n) {
			case H265VPS:
				p.VPS = cp
			case H265SPS:
				p.SPS = cp
			case H265PPS:
				p.PPS = cp
			}
		} else {
			switch H264Type(n) {
			case H264SPS:
				p.SPS = cp
			case H264PPS:
				p.PPS = cp
			}
		}
	}
}

// IsParamSet reports whether n is a VPS/SPS/PPS.
func IsParamSet(codec string, n []byte) bool {
	if codec == "h265" {
		t := H265Type(n)
		return t == H265VPS || t == H265SPS || t == H265PPS
	}
	t := H264Type(n)
	return t == H264SPS || t == H264PPS
}

// IsAUD reports whether n is an access unit delimiter (dropped for RTP).
func IsAUD(codec string, n []byte) bool {
	if codec == "h265" {
		return H265Type(n) == H265AUD
	}
	return H264Type(n) == H264AUD
}

// PrependParams returns nalus with the parameter sets in front, unless the
// access unit already carries them. Sending them with every keyframe lets a
// viewer that joins (or reconnects) mid-stream start decoding immediately.
func PrependParams(codec string, p ParamSets, nalus [][]byte) [][]byte {
	for _, n := range nalus {
		if IsParamSet(codec, n) {
			return nalus
		}
	}
	out := make([][]byte, 0, len(nalus)+3)
	if codec == "h265" && p.VPS != nil {
		out = append(out, p.VPS)
	}
	if p.SPS != nil {
		out = append(out, p.SPS)
	}
	if p.PPS != nil {
		out = append(out, p.PPS)
	}
	return append(out, nalus...)
}
