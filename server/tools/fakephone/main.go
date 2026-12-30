// Command fakephone pretends to be the phone-side camera server, for testing
// sightline (app-free mode) without a phone. It reads an Annex-B H.264/H.265 file and
// serves it in scrcpy's wire format, paced in real time, to each client that
// connects.
//
//	ffmpeg -f lavfi -i testsrc2=size=1920x1080:rate=30 -t 10 -c:v libx264 -g 30 -bf 0 clip.h264
//	go run ./tools/fakephone -in clip.h264 -fps 30 -listen 127.0.0.1:27183
//	sightline run -debug-source 127.0.0.1:27183
package main

import (
	"flag"
	"log"
	"net"
	"os"
	"time"

	"github.com/ifeelsam/sightline/server/internal/h26x"
	"github.com/ifeelsam/sightline/server/internal/scrcpy"
)

type frame struct {
	data []byte
	key  bool
}

func main() {
	in := flag.String("in", "", "Annex-B elementary stream")
	codec := flag.String("codec", "h264", "h264 or h265")
	fps := flag.Int("fps", 30, "frame rate")
	width := flag.Int("width", 1920, "width reported in the session packet")
	height := flag.Int("height", 1080, "height reported in the session packet")
	listen := flag.String("listen", "127.0.0.1:27183", "address to listen on")
	loop := flag.Bool("loop", true, "loop the clip forever")
	stopAfter := flag.Duration("stop-after", 0, "close each connection after this long (simulates a dropout)")
	flag.Parse()

	buf, err := os.ReadFile(*in)
	if err != nil {
		log.Fatal(err)
	}
	config, frames := split(*codec, buf)
	log.Printf("%d frames, config %d bytes", len(frames), len(config))

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	id := scrcpy.CodecH264
	if *codec == "h265" {
		id = scrcpy.CodecH265
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go serve(conn, id, *width, *height, *fps, config, frames, *loop, *stopAfter)
	}
}

func serve(conn net.Conn, codec uint32, w, h, fps int, config []byte, frames []frame, loop bool, stopAfter time.Duration) {
	defer conn.Close()
	wr := scrcpy.Writer{W: conn}
	if wr.Header(codec, true) != nil || wr.Session(w, h) != nil ||
		wr.Packet(scrcpy.Packet{Config: true, Data: config}) != nil {
		return
	}
	interval := time.Second / time.Duration(fps)
	start := time.Now()
	for n := 0; ; n++ {
		if !loop && n >= len(frames) {
			return
		}
		if stopAfter > 0 && time.Since(start) > stopAfter {
			log.Print("simulated dropout")
			return
		}
		f := frames[n%len(frames)]
		pts := int64(n) * int64(interval/time.Microsecond)
		if err := wr.Packet(scrcpy.Packet{KeyFrame: f.key, PTS: pts, Data: f.data}); err != nil {
			return
		}
		time.Sleep(time.Until(start.Add(time.Duration(n+1) * interval)))
	}
}

// split groups NAL units into access units the way MediaCodec emits them:
// one config buffer with the parameter sets, then one buffer per frame.
func split(codec string, buf []byte) ([]byte, []frame) {
	var config []byte
	var frames []frame
	var cur []byte
	var curKey bool
	sc := []byte{0, 0, 0, 1}
	flush := func() {
		if cur != nil {
			frames = append(frames, frame{data: cur, key: curKey})
			cur, curKey = nil, false
		}
	}
	for _, n := range h26x.SplitAnnexB(buf) {
		if h26x.IsParamSet(codec, n) {
			if len(frames) == 0 && cur == nil {
				config = append(append(config, sc...), n...)
			}
			continue
		}
		if h26x.IsAUD(codec, n) {
			continue
		}
		var vcl, key, firstSlice bool
		if codec == "h265" {
			t := h26x.H265Type(n)
			vcl, key = t < 32, t >= 16 && t <= 21
			firstSlice = vcl && len(n) > 2 && n[2]&0x80 != 0
		} else {
			t := h26x.H264Type(n)
			vcl, key = t >= 1 && t <= 5, t == 5
			// first_mb_in_slice == 0 is encoded as a leading '1' bit.
			firstSlice = vcl && len(n) > 1 && n[1]&0x80 != 0
		}
		if !vcl {
			continue // SEI etc. are not needed for the test
		}
		if firstSlice {
			flush()
			curKey = key
		}
		cur = append(append(cur, sc...), n...)
	}
	flush()
	return config, frames
}
