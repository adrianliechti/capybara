package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Whoever knows the password of the machine gets a session, which ends by
// itself. The page keeps the number of the session, not the password, and sends
// it in a header. A cookie would also go to the workloads, because cookies do
// not tell the ports of an address apart, and other sites could make the browser
// use it.

const (
	maxSessions = 16
	idleSession = time.Hour
	longSession = 12 * time.Hour

	// The page sends it after a click, a key or a part of an upload.
	activeHeader = "Active"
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
	return true
}

// use keeps a session from ending while somebody works with it. That a page is
// open is not enough, because it asks for the state all the time.
func (s *sessions) use(id string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o := s.open[sha256.Sum256([]byte(id))]; o != nil && !o.over(now) {
		o.used = now
	}
}

func (s *sessions) end(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, sha256.Sum256([]byte(id)))
}

// only ends all the others.
func (s *sessions) only(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	own := sha256.Sum256([]byte(id))
	for key := range s.open {
		if key != own {
			delete(s.open, key)
		}
	}
}

func (s *sessions) count(now time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, o := range s.open {
		if !o.over(now) {
			n++
		}
	}
	return n
}

func sessionOf(r *http.Request) string {
	scheme, id, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if scheme != "Session" {
		return ""
	}
	return id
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
