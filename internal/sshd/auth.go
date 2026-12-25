package sshd

import (
	"bytes"
	"net/netip"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Only plain public keys grant access. Never silently discard restrictions
// such as from= or command=. A bad line does not discard later keys.
func authorized(data []byte, offered ssh.PublicKey) bool {
	if _, cert := offered.(*ssh.Certificate); cert {
		return false
	}
	want := offered.Marshal()
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		key, _, options, _, err := ssh.ParseAuthorizedKey(line)
		if err == nil && len(options) == 0 && bytes.Equal(key.Marshal(), want) {
			return true
		}
	}
	return false
}

// guesses slows down who tries passwords. An address has ten wrong ones, and then
// another one every five seconds. Meanwhile not even the right one works there,
// or the answer would tell. Existing connections and public keys are unaffected.
type guesses struct {
	mu    sync.Mutex
	wrong map[netip.Addr]time.Time // when all of them are forgotten
}

const (
	freeGuesses  = 10
	guessPause   = 5 * time.Second
	maxAddresses = 1000
)

func (g *guesses) allow(from netip.Addr, now time.Time, right func() bool) bool {
	from = from.Unmap()
	g.mu.Lock()
	defer g.mu.Unlock()
	until := g.wrong[from]
	if until.Before(now) {
		until = now
	}
	if until.Sub(now) > (freeGuesses-1)*guessPause {
		return false
	}
	if right() {
		return true
	}
	if len(g.wrong) >= maxAddresses {
		g.forget(now)
	}
	if g.wrong == nil {
		g.wrong = map[netip.Addr]time.Time{}
	}
	g.wrong[from] = until.Add(guessPause)
	return false
}

// forget makes room, for the price of some more guesses.
func (g *guesses) forget(now time.Time) {
	for from, until := range g.wrong {
		if until.Before(now) {
			delete(g.wrong, from)
		}
	}
	if len(g.wrong) >= maxAddresses {
		clear(g.wrong)
	}
}
