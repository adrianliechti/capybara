package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Whoever knows the password of the machine gets a session, which ends by
// itself. Clients keep the number of the session, not the password, and
// send it in a header. A cookie would also go to the guests, because cookies do
// not tell the ports of an address apart, and other sites could make the browser
// use it.

const (
	maxSessions = 16
	idleSession = time.Hour
	longSession = 12 * time.Hour
)

type sessions struct {
	mu   sync.Mutex
	open map[[32]byte]*session // by the hash of the number
}

type session struct {
	since, used time.Time
	program     bool // unrestricted client
}

func (s *session) over(now time.Time) bool {
	return now.Sub(s.used) > idleSession && !s.program || now.Sub(s.since) > longSession
}

func (s *sessions) start(now time.Time, program bool) string {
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
	s.open[sha256.Sum256([]byte(text))] = &session{now, now, program}
	return text
}

func (s *sessions) valid(id string, now time.Time) (ok, program bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.open[sha256.Sum256([]byte(id))]
	if o == nil || o.over(now) {
		return false, false
	}
	o.used = now
	return true, o.program
}

func (s *sessions) end(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, sha256.Sum256([]byte(id)))
}

// guesses slows down who tries passwords. An address has ten wrong ones, and then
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

// try checks a password and returns how long the address has to wait if nobody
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

func (s *Service) allow(w http.ResponseWriter, r *http.Request) bool {
	scheme, id, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	ok, program := s.sessions.valid(id, time.Now())
	if scheme != "Session" || !ok || !program && !localName(r.Host) {
		http.Error(w, "There is no session, or it is over. Log in again.", http.StatusUnauthorized)
		return false
	}
	// Restricted sessions cannot use the shell, which could show the record of the
	// password, nor another kernel, which could do anything.
	if !program && (r.URL.Path == "/v1/files" || r.URL.Path == "/v1/command" || r.URL.Path == "/v1/update" && r.Method != "GET") {
		http.Error(w, "This operation requires a program session.", http.StatusForbidden)
		return false
	}
	return true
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

// Authenticate charges SSH and HTTPS attempts to the same per-address limit.
func (s *Service) Authenticate(from netip.Addr, password string, right func(string) (bool, error)) (ok bool, wait time.Duration, problem error) {
	ok, wait = s.guesses.try(from.Unmap(), time.Now(), func() bool {
		var accepted bool
		accepted, problem = right(password)
		return accepted
	})
	return
}

func (s *Service) logIn(w http.ResponseWriter, r *http.Request, right func(string) (bool, error)) error {
	// No other site can make a browser send this kind of contents.
	if r.Header.Get("Content-Type") != "application/json" {
		return refuse(http.StatusUnsupportedMediaType, "The request is not valid: it is not JSON.")
	}
	var in struct {
		Password string `json:"password"`
		Program  bool   `json:"program"` // request administrative commands
	}
	if err := take(w, r, &in); err != nil {
		return err
	}
	from, _ := netip.ParseAddrPort(r.RemoteAddr)
	ok, wait, problem := s.Authenticate(from.Addr(), in.Password, right)
	switch {
	case wait > 0:
		seconds := strconv.Itoa(int(wait/time.Second) + 1)
		w.Header().Set("Retry-After", seconds)
		return refuse(http.StatusTooManyRequests, "Too many wrong passwords. Try again in %s seconds.", seconds)
	case problem != nil:
		return problem
	case !ok:
		return refuse(http.StatusUnauthorized, "This is not the password of this machine.")
	}
	return reply(w, map[string]string{"session": s.sessions.start(time.Now(), in.Program)})
}

func (s *Service) logOut(w http.ResponseWriter, r *http.Request) error {
	_, id, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	s.sessions.end(id)
	return nil
}
