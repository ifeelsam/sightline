package mp4

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ifeelsam/sightline/server/internal/aac"
	"github.com/ifeelsam/sightline/server/internal/h26x"
)

func need(t *testing.T, bins ...string) {
	for _, b := range bins {
		if _, err := exec.LookPath(b); err != nil {
			t.Skip(b + " not installed")
		}
	}
}

// accessUnits groups NAL units into frames (first slice starts a new AU).
func accessUnits(codec string, es []byte) (h26x.ParamSets, [][]byte, []bool) {
	var ps h26x.ParamSets
	var aus [][]byte
	var keys []bool
	for _, n := range h26x.SplitAnnexB(es) {
		if h26x.IsParamSet(codec, n) {
			ps.Extract(codec, [][]byte{n})
			continue
		}
		var vcl, key, first bool
		if codec == "h265" {
			tt := h26x.H265Type(n)
			vcl, key, first = tt < 32, tt >= 16 && tt <= 21, tt < 32 && n[2]&0x80 != 0
		} else {
			tt := h26x.H264Type(n)
			vcl, key, first = tt >= 1 && tt <= 5, tt == 5, tt >= 1 && tt <= 5 && n[1]&0x80 != 0
		}
		if !vcl {
			continue
		}
		if first {
			aus = append(aus, nil)
			keys = append(keys, key)
		}
		aus[len(aus)-1] = append(append(aus[len(aus)-1], 0, 0, 0, 1), n...)
	}
	return ps, aus, keys
}

func TestRecordVideoAndAudio(t *testing.T) {
	need(t, "ffmpeg", "ffprobe")
	for _, codec := range []string{"h264", "h265"} {
		t.Run(codec, func(t *testing.T) {
			dir := t.TempDir()
			enc, fmtName := "libx264", "h264"
			if codec == "h265" {
				enc, fmtName = "libx265", "hevc"
			}
			es := filepath.Join(dir, "v.es")
			ad := filepath.Join(dir, "a.aac")
			run(t, "ffmpeg", "-loglevel", "error", "-y", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=30", "-t", "4",
				"-c:v", enc, "-g", "30", "-bf", "0", "-pix_fmt", "yuv420p", "-f", fmtName, es)
			run(t, "ffmpeg", "-loglevel", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "4",
				"-c:a", "aac", "-ac", "1", "-f", "adts", ad)
			vb, _ := os.ReadFile(es)
			ab, _ := os.ReadFile(ad)
			ps, aus, keys := accessUnits(codec, vb)
			frames, asc, rate, ch, err := aac.ParseADTS(ab)
			if err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(dir, "rec.mp4")
			rec, err := NewRecorder(out, []Track{
				{Video: true, Codec: codec, Width: 640, Height: 360, Params: ps},
				{Codec: "aac", ASC: asc, SampleRate: rate, Channels: ch},
			})
			if err != nil {
				t.Fatal(err)
			}
			// Interleave by timestamp, as frames arrive from a phone.
			vi, ai := 0, 0
			for vi < len(aus) || ai < len(frames) {
				vpts := int64(vi) * 1_000_000 / 30
				apts := int64(ai) * 1024 * 1_000_000 / int64(rate)
				if vi < len(aus) && (ai >= len(frames) || vpts <= apts) {
					if err := rec.Write(0, aus[vi], vpts, keys[vi]); err != nil {
						t.Fatal(err)
					}
					vi++
				} else {
					if err := rec.Write(1, frames[ai], apts, true); err != nil {
						t.Fatal(err)
					}
					ai++
				}
				if vi == 60 { // mid-recording, the fragmented file must already play
					probe(t, out+".part.mp4")
				}
			}
			path, err := rec.Finish()
			if err != nil || path != out {
				t.Fatal(path, err)
			}
			info := probe(t, out)
			if !strings.Contains(info, `"codec_type": "video"`) || !strings.Contains(info, `"codec_type": "audio"`) {
				t.Fatalf("missing a stream: %s", info)
			}
			var p struct {
				Format struct {
					Duration string `json:"duration"`
				} `json:"format"`
				Streams []struct {
					Frames string `json:"nb_frames"`
					Width  int    `json:"width"`
				} `json:"streams"`
			}
			if err := json.Unmarshal([]byte(info), &p); err != nil || len(p.Streams) < 2 {
				t.Fatalf("ffprobe output: %v %s", err, info)
			}
			if p.Streams[0].Frames != "120" || p.Streams[0].Width != 640 || !strings.HasPrefix(p.Format.Duration, "4.0") {
				t.Fatalf("unexpected result: %+v", p)
			}
			// Full decode must be clean.
			cmd := exec.Command("ffmpeg", "-v", "error", "-i", out, "-f", "null", "-")
			if b, err := cmd.CombinedOutput(); err != nil || len(b) > 0 {
				t.Fatalf("decode errors: %s %v", b, err)
			}
			// faststart: moov before mdat.
			head, _ := os.ReadFile(out)
			if strings.Index(string(head[:4096]), "moov") < 0 {
				t.Fatal("moov is not at the front")
			}
			if _, err := os.Stat(out + ".part.mp4"); !os.IsNotExist(err) {
				t.Fatal("part file left behind")
			}
		})
	}
}

func run(t *testing.T, name string, args ...string) {
	t.Helper()
	if b, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, b)
	}
}

func probe(t *testing.T, path string) string {
	t.Helper()
	b, err := exec.Command("ffprobe", "-v", "error", "-show_format", "-show_streams", "-count_frames", "-of", "json", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v\n%s", path, err, b)
	}
	return string(b)
}
