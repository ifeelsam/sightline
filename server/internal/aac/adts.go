// Package aac splits ADTS streams into raw AAC frames (test tools only; the
// phone sends raw frames and its AudioSpecificConfig directly).
package aac

import "errors"

var rates = []int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

// ParseADTS returns the raw frames, the AudioSpecificConfig, sample rate and
// channel count of an ADTS buffer.
func ParseADTS(b []byte) (frames [][]byte, asc []byte, rate, channels int, err error) {
	for len(b) >= 7 {
		if b[0] != 0xff || b[1]&0xf0 != 0xf0 {
			return nil, nil, 0, 0, errors.New("lost ADTS sync")
		}
		profile := int(b[2]>>6) + 1
		ri := int(b[2] >> 2 & 0xf)
		ch := int(b[2]&1)<<2 | int(b[3]>>6)
		flen := int(b[3]&3)<<11 | int(b[4])<<3 | int(b[5]>>5)
		hlen := 7
		if b[1]&1 == 0 {
			hlen = 9
		}
		if flen < hlen || flen > len(b) || ri >= len(rates) {
			return nil, nil, 0, 0, errors.New("bad ADTS frame")
		}
		if asc == nil {
			asc = []byte{byte(profile<<3 | ri>>1), byte(ri&1<<7 | ch<<3)}
			rate, channels = rates[ri], ch
		}
		frames = append(frames, b[hlen:flen])
		b = b[flen:]
	}
	return frames, asc, rate, channels, nil
}
