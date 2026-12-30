package h26x

import (
	"bytes"
	"testing"
)

func TestSplitAnnexB(t *testing.T) {
	buf := []byte{0, 0, 0, 1, 0x67, 1, 2, 0, 0, 1, 0x68, 3, 0, 0, 0, 1, 0x65, 4, 0, 5}
	got := SplitAnnexB(buf)
	want := [][]byte{{0x67, 1, 2}, {0x68, 3}, {0x65, 4, 0, 5}}
	if len(got) != len(want) {
		t.Fatalf("got %d nalus: %x", len(got), got)
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Errorf("nalu %d: %x want %x", i, got[i], want[i])
		}
	}
}

func TestParamsH264(t *testing.T) {
	var p ParamSets
	p.Extract("h264", SplitAnnexB([]byte{0, 0, 0, 1, 0x67, 0x64, 0, 0x28, 0, 0, 0, 1, 0x68, 0xee}))
	if !p.Complete("h264") {
		t.Fatal("expected complete params")
	}
	au := PrependParams("h264", p, [][]byte{{0x65, 1}})
	if len(au) != 3 || H264Type(au[0]) != H264SPS || H264Type(au[1]) != H264PPS {
		t.Fatalf("prepend: %x", au)
	}
	if again := PrependParams("h264", p, au); len(again) != 3 {
		t.Fatal("parameter sets were added twice")
	}
}

func TestParamsH265(t *testing.T) {
	var p ParamSets
	p.Extract("h265", [][]byte{{32 << 1, 1}, {33 << 1, 1}, {34 << 1, 1}})
	if !p.Complete("h265") {
		t.Fatal("expected complete h265 params")
	}
	if !IsAUD("h265", []byte{35 << 1, 1}) || IsAUD("h264", []byte{0x65}) {
		t.Fatal("AUD detection")
	}
}
