package h26x

import (
	"errors"
	"fmt"
	"strings"
)

// RBSP removes emulation-prevention bytes (00 00 03 -> 00 00).
func RBSP(n []byte) []byte {
	out := make([]byte, 0, len(n))
	zeros := 0
	for _, b := range n {
		if zeros >= 2 && b == 3 {
			zeros = 0
			continue
		}
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
		out = append(out, b)
	}
	return out
}

// HEVCPTL is the general profile_tier_level of an H.265 SPS.
type HEVCPTL struct {
	Byte0        byte    // profile_space(2) tier(1) profile_idc(5)
	Compat       [4]byte // profile compatibility flags
	Constraint   [6]byte
	Level        byte
	MaxSubLayers int // sps_max_sub_layers_minus1 + 1
	Nesting      bool
}

func ParseHEVCPTL(sps []byte) (HEVCPTL, error) {
	r := RBSP(sps)
	if len(r) < 15 {
		return HEVCPTL{}, errors.New("H.265 SPS too short")
	}
	var p HEVCPTL
	p.MaxSubLayers = int(r[2]>>1&7) + 1
	p.Nesting = r[2]&1 == 1
	p.Byte0 = r[3]
	copy(p.Compat[:], r[4:8])
	copy(p.Constraint[:], r[8:14])
	p.Level = r[14]
	return p, nil
}

// CodecString returns the WebCodecs/MSE codec string for a video config.
func CodecString(codec string, ps ParamSets) (string, error) {
	if codec == "h265" {
		if ps.SPS == nil {
			return "", errors.New("no SPS")
		}
		p, err := ParseHEVCPTL(ps.SPS)
		if err != nil {
			return "", err
		}
		space := []string{"", "A", "B", "C"}[p.Byte0>>6]
		profile := p.Byte0 & 0x1f
		compat := uint32(p.Compat[0])<<24 | uint32(p.Compat[1])<<16 | uint32(p.Compat[2])<<8 | uint32(p.Compat[3])
		var rev uint32
		for i := 0; i < 32; i++ {
			if compat&(1<<i) != 0 {
				rev |= 1 << (31 - i)
			}
		}
		tier := "L"
		if p.Byte0&0x20 != 0 {
			tier = "H"
		}
		s := fmt.Sprintf("hvc1.%s%d.%X.%s%d", space, profile, rev, tier, p.Level)
		cons := p.Constraint[:]
		for len(cons) > 0 && cons[len(cons)-1] == 0 {
			cons = cons[:len(cons)-1]
		}
		var parts []string
		for _, b := range cons {
			parts = append(parts, fmt.Sprintf("%X", b))
		}
		if len(parts) > 0 {
			s += "." + strings.Join(parts, ".")
		}
		return s, nil
	}
	if len(ps.SPS) < 4 {
		return "", errors.New("no SPS")
	}
	return fmt.Sprintf("avc1.%02x%02x%02x", ps.SPS[1], ps.SPS[2], ps.SPS[3]), nil
}

// AVCC builds an AVCDecoderConfigurationRecord.
func AVCC(ps ParamSets) []byte {
	b := []byte{1, ps.SPS[1], ps.SPS[2], ps.SPS[3], 0xff, 0xe1}
	b = append(b, byte(len(ps.SPS)>>8), byte(len(ps.SPS)))
	b = append(b, ps.SPS...)
	b = append(b, 1, byte(len(ps.PPS)>>8), byte(len(ps.PPS)))
	b = append(b, ps.PPS...)
	if p := ps.SPS[1]; p == 100 || p == 110 || p == 122 || p == 144 {
		// High profiles: chroma 4:2:0, 8-bit, no SPS extensions.
		b = append(b, 0xfd, 0xf8, 0xf8, 0)
	}
	return b
}

// HVCC builds an HEVCDecoderConfigurationRecord (4:2:0, 8-bit assumed).
func HVCC(ps ParamSets) ([]byte, error) {
	p, err := ParseHEVCPTL(ps.SPS)
	if err != nil {
		return nil, err
	}
	b := []byte{1, p.Byte0}
	b = append(b, p.Compat[:]...)
	b = append(b, p.Constraint[:]...)
	b = append(b, p.Level, 0xf0, 0x00, 0xfc, 0xfd, 0xf8, 0xf8, 0, 0)
	nest := byte(0)
	if p.Nesting {
		nest = 1
	}
	b = append(b, byte(p.MaxSubLayers&7)<<3|nest<<2|3, 3)
	for _, n := range []struct {
		t    byte
		data []byte
	}{{H265VPS, ps.VPS}, {H265SPS, ps.SPS}, {H265PPS, ps.PPS}} {
		b = append(b, 0x80|n.t, 0, 1, byte(len(n.data)>>8), byte(len(n.data)))
		b = append(b, n.data...)
	}
	return b, nil
}

// AudioCodecString for AAC from its AudioSpecificConfig.
func AudioCodecString(asc []byte) string {
	if len(asc) == 0 {
		return "mp4a.40.2"
	}
	return fmt.Sprintf("mp4a.40.%d", asc[0]>>3)
}

// ToLengthPrefixed converts an Annex-B access unit to the 4-byte
// length-prefixed form used in MP4 samples, dropping access unit delimiters.
func ToLengthPrefixed(codec string, au []byte) []byte {
	nalus := SplitAnnexB(au)
	n := 0
	for _, x := range nalus {
		n += 4 + len(x)
	}
	out := make([]byte, 0, n)
	for _, x := range nalus {
		if IsAUD(codec, x) {
			continue
		}
		l := len(x)
		out = append(out, byte(l>>24), byte(l>>16), byte(l>>8), byte(l))
		out = append(out, x...)
	}
	return out
}
