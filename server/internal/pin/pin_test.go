package pin

import (
	"testing"
	"time"
)

func TestGuard(t *testing.T) {
	now := time.Now()
	g := &Guard{PIN: "4321", now: func() time.Time { return now }}
	check := func(what, ip, pin string, want error) {
		t.Helper()
		if err := g.Check(ip, pin); err != want {
			t.Fatalf("%s: got %v, want %v", what, err, want)
		}
	}
	for range maxWrong {
		check("wrong", "a", "0000", ErrWrong)
	}
	check("right PIN while blocked", "a", "4321", ErrBlocked)
	check("another address", "b", "4321", nil)
	now = now.Add(window)
	check("after waiting", "a", "4321", nil)
	if err := new(Guard).Check("a", "anything"); err != nil {
		t.Fatal("no PIN set:", err)
	}
}
