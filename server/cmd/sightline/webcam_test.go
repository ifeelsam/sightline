package main

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"testing"
)

type limited struct {
	bytes.Buffer
	max int
}

func (l *limited) Write(p []byte) (int, error) {
	if l.Len() >= l.max {
		return 0, errors.New("full")
	}
	return l.Buffer.Write(p)
}

func TestWebcamKeepsAPictureWhileTheCameraIsAway(t *testing.T) {
	const size = 16 * 16 * 3 / 2
	runs := 0
	out := &limited{max: 14 * size}
	// Each run of the decoder prints two pictures and half of a third.
	err := feedWebcam(context.Background(), out, 16, 16, func(ctx context.Context) *exec.Cmd {
		runs++
		letter := string(rune('a' + runs - 1))
		return exec.CommandContext(ctx, "sh", "-c", "sleep 0.3; head -c 960 /dev/zero | tr '\\0' "+letter)
	})
	if err == nil {
		t.Fatal("must stop when the device fails")
	}
	var got []byte // one letter per picture
	for b := out.Bytes(); len(b) >= size; b = b[size:] {
		if !bytes.Equal(b[:256], bytes.Repeat(b[:1], 256)) {
			t.Fatal("mixed pictures")
		}
		if len(got) == 0 || got[len(got)-1] != b[0] {
			got = append(got, b[0])
		}
	}
	if len(got) < 3 || string(got[:3]) != "\x10ab" {
		t.Fatalf("want black, then a, then b; got %q", got)
	}
}
