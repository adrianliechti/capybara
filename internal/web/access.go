package web

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A program shows the token with every request. A browser shows it once and
// gets a session for it, which ends by itself. The page keeps the number of
// the session, not the token, and sends it in a header. A cookie would also go
// to the guests, because cookies do not tell the ports of an address apart, and
// other sites could make the browser use it.

const (
	maxSessions = 16
	idleSession = time.Hour // a page that nobody sees asks for nothing
	longSession = 12 * time.Hour
)

type sessions struct {
	mu   sync.Mutex
	open map[[32]byte]*session // by the hash of the number
}

type session struct{ since, used time.Time }

func (s *session) over(now time.Time) bool {
	return now.Sub(s.used) > idleSession || now.Sub(s.since) > longSession
}

func (s *sessions) start(now time.Time) string {
	var id [32]byte
	rand.Read(id[:])
	text := base64.RawURLEncoding.EncodeToString(id[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open == nil {
		s.open = map[[32]byte]*session{}
	}
	var oldest [32]byte
	for key, o := range s.open {
		if o.over(now) {
			delete(s.open, key)
		} else if first := s.open[oldest]; first == nil || o.used.Before(first.used) {
			oldest = key
		}
	}
	if len(s.open) >= maxSessions {
		delete(s.open, oldest)
	}
	s.open[sha256.Sum256([]byte(text))] = &session{now, now}
	return text
}

func (s *sessions) valid(id string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.open[sha256.Sum256([]byte(id))]
	if o == nil || o.over(now) {
		return false
	}
	o.used = now
	return true
}

func (s *sessions) end(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, sha256.Sum256([]byte(id)))
}

// guesses slows down who tries tokens. An address has ten wrong ones, and then
// another one every five seconds. Meanwhile not even the right one works there,
// or the answer would tell. Sessions go on.
type guesses struct {
	mu    sync.Mutex
	wrong map[netip.Addr]time.Time // when all of them are forgotten
}

const (
	freeGuesses  = 10
	guessPause   = 5 * time.Second
	maxAddresses = 1000
)

// try checks a token and returns how long the address has to wait if nobody
// looked at it.
func (g *guesses) try(from netip.Addr, now time.Time, right func() bool) (ok bool, wait time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	until := g.wrong[from]
	if until.Before(now) {
		until = now
	}
	if wait = until.Sub(now) - (freeGuesses-1)*guessPause; wait > 0 {
		return false, wait
	}
	if right() {
		return true, 0
	}
	if len(g.wrong) >= maxAddresses {
		g.forget(now)
	}
	if g.wrong == nil {
		g.wrong = map[netip.Addr]time.Time{}
	}
	g.wrong[from] = until.Add(guessPause)
	return false, 0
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

func (s *Service) allow(w http.ResponseWriter, r *http.Request, token string) bool {
	scheme, secret, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	switch scheme {
	case "Session":
		if !localName(r.Host) || !s.sessions.valid(secret, time.Now()) {
			http.Error(w, "The session is over. Log in again.", http.StatusUnauthorized)
			return false
		}
		// The pages do not need the shell, which could show the token, nor another
		// kernel, which could do anything.
		if r.URL.Path == "/v1/command" || r.URL.Path == "/v1/update" && r.Method != "GET" {
			http.Error(w, "This needs the token.", http.StatusForbidden)
			return false
		}
		return true
	case "Bearer":
		from, _ := netip.ParseAddrPort(r.RemoteAddr)
		ok, wait := s.guesses.try(from.Addr(), time.Now(), func() bool {
			got, want := sha256.Sum256([]byte(secret)), sha256.Sum256([]byte(token))
			return subtle.ConstantTimeCompare(got[:], want[:]) == 1
		})
		if wait > 0 {
			seconds := strconv.Itoa(int(wait/time.Second) + 1)
			w.Header().Set("Retry-After", seconds)
			http.Error(w, "Too many wrong tokens. Try again in "+seconds+" seconds.", http.StatusTooManyRequests)
			return false
		}
		if ok {
			return true
		}
	}
	http.Error(w, "wrong token", http.StatusUnauthorized)
	return false
}

// localName tells whether nobody on the Internet can own the name that a
// browser has for this machine. Under any other one, the page could belong to
// somebody who made the name lead here (DNS rebinding).
func localName(host string) bool {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return true
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if !strings.Contains(host, ".") {
		return host != ""
	}
	for _, end := range []string{".local", ".lan", ".home", ".internal", ".home.arpa", ".localdomain", ".localhost"} {
		if strings.HasSuffix(host, end) {
			return true
		}
	}
	return false
}

func (s *Service) logIn(w http.ResponseWriter, r *http.Request) error {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return refuse(http.StatusForbidden, "Only the token starts a session.")
	}
	return reply(w, map[string]string{"session": s.sessions.start(time.Now())})
}

func (s *Service) logOut(w http.ResponseWriter, r *http.Request) error {
	_, id, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	s.sessions.end(id)
	return nil
}
