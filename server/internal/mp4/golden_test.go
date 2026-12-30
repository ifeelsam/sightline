package mp4

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"github.com/ifeelsam/sightline/server/internal/h26x"
)

// The Android app has its own copy of this MP4 writer. Both are checked against
// testdata/golden.json (android: Mp4Test). After a deliberate change, run
// UPDATE_GOLDEN=1 go test ./internal/mp4 and update the app to match.
func TestGolden(t *testing.T) {
	const file = "testdata/golden.json"
	type track struct {
		Codec  string `json:"codec"`
		Config string `json:"config"` // Annex-B parameter sets, or the AudioSpecificConfig
		String string `json:"string"`
		Init   string `json:"init"`
	}
	configs := []track{
		{Codec: "h264", Config: "0000000167640028acd940780227e5c0440000000168ebe3cb22c0"},
		{Codec: "h264", Config: "00000001674200298d680780227e50000000000168ce3c80"},
		{Codec: "h265", Config: "0000000140010c01ffff01600000030090000003000003007b9598090000000142010101600000030090000003000003007ba003c08010e5965660000000014401c172b46240"},
		{Codec: "aac", Config: "1188"},
	}
	golden := map[string]any{}
	var out []track
	var all []Track
	for _, c := range configs {
		raw, _ := hex.DecodeString(c.Config)
		tr := Track{Codec: c.Codec}
		if c.Codec == "aac" {
			tr.ASC, tr.SampleRate, tr.Channels = raw, 48000, 1
			c.String = h26x.AudioCodecString(raw)
		} else {
			tr.Video, tr.Width, tr.Height = true, 1920, 1080
			tr.Params.Extract(c.Codec, h26x.SplitAnnexB(raw))
			s, err := h26x.CodecString(c.Codec, tr.Params)
			if err != nil {
				t.Fatal(err)
			}
			c.String = s
		}
		b, err := InitSegment([]Track{tr})
		if err != nil {
			t.Fatal(err)
		}
		c.Init = hex.EncodeToString(b)
		out, all = append(out, c), append(all, tr)
	}
	both, err := InitSegment([]Track{all[0], all[3]})
	if err != nil {
		t.Fatal(err)
	}
	golden["tracks"], golden["init"] = out, hex.EncodeToString(both)
	golden["fragment"] = hex.EncodeToString(Fragment(7, [][]Sample{
		{{Data: []byte{1, 2, 3}, Duration: 3000, Key: true}, {Data: []byte{4}, Duration: 3003}},
		{{Data: []byte{5, 6}, Duration: 1024, Key: true}},
	}, []uint64{90000, 48000}))
	golden["access_unit"] = map[string]string{
		"annexb": "00000001091000000001650102030000010000010161aabb0000",
		"mp4":    hex.EncodeToString(h26x.ToLengthPrefixed("h264", mustHex("00000001091000000001650102030000010000010161aabb0000"))),
	}
	got, _ := json.MarshalIndent(golden, "", "  ")
	got = append(got, '\n')
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(file, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("MP4 output changed; see the comment on this test\n%s", got)
	}
}

func mustHex(s string) []byte { b, _ := hex.DecodeString(s); return b }
