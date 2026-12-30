// Package pin checks the hub PIN and slows down guessing.
package pin

import (
	"crypto/subtle"
	"errors"
	"sync"
	"time"
)

const (
	maxWrong = 5
	window   = 5 * time.Minute
)

var (
	ErrWrong   = errors.New("wrong PIN")
	ErrBlocked = errors.New("too many wrong PINs; wait a few minutes")
)

// Guard allows a few wrong PINs per address, then refuses even the right one.
type Guard struct {
	PIN string // empty = no PIN needed

	mu    sync.Mutex
	wrong map[string][]time.Time
	now   func() time.Time // replaced in tests
}

func (g *Guard) Check(ip, given string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	if g.now != nil {
		now = g.now()
	}
	var recent []time.Time
	for _, t := range g.wrong[ip] {
		if now.Sub(t) < window {
			recent = append(recent, t)
		}
	}
	if len(recent) >= maxWrong {
		return ErrBlocked
	}
	if g.PIN != "" && subtle.ConstantTimeCompare([]byte(given), []byte(g.PIN)) != 1 {
		if g.wrong == nil {
			g.wrong = map[string][]time.Time{}
		}
		g.wrong[ip] = append(recent, now)
		return ErrWrong
	}
	delete(g.wrong, ip)
	return nil
}
