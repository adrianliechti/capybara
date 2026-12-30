// Package web serves the web console: a page, and the calls that it makes.
// guest/web.go connects it to the kernel.
package web

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/sshd"
	"github.com/adrianliechti/capybara/internal/status"
)

// System is what the console needs from the kernel.
type System struct {
	Password func(string) bool
	// SetPassword also ends the SSH sessions of the old one.
	SetPassword func(string) error
	Live        func() (*status.Live, error)
	Run         func(line string) (string, error) // of the shell

	// Attach shows the console of a workload from its last output on until
	// the workload ends. Enter starts a shell in a container, and Shell one of
	// the machine. Both end with the context.
	Attach func(ctx context.Context, name string, in io.Reader, out io.Writer) error
	Enter  func(ctx context.Context, name string, in io.Reader, out io.Writer) error
	Shell  func(ctx context.Context, size sshd.Window, changes <-chan sshd.Window, in io.Reader, out io.Writer) error

	Storage func() (*status.Storage, error)
	Update  func() (any, error) // the versions
	Files   files.FS
	Volumes sshd.Volumes
}

const (
	maxConnections = 32
	maxTerminals   = 16
	freshFor       = 500 * time.Millisecond // for all the pages that ask
)

type Server struct {
	sys      System
	pages    map[string]page
	sessions sessions
	guesses  sshd.Guesses
	edit     sync.Mutex    // one change of the keys or the update after the other
	patience time.Duration // with what somebody without a session sends
	recheck  time.Duration // how often a terminal looks if its session is over

	mu        sync.Mutex // for what follows
	live      []byte
	liveAt    time.Time
	terminals map[string]*terminal
	tickets   map[string]ticket
}

func New(sys System) *Server {
	return &Server{sys: sys, pages: pages(), patience: 10 * time.Second, recheck: 10 * time.Second, terminals: map[string]*terminal{}, tickets: map[string]ticket{}}
}

// Serve owns the listener.
func (s *Server) Serve(ln net.Listener, certificate tls.Certificate) error {
	h := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12},
		// Browsers that do not know the certificate yet end many handshakes.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	return h.ServeTLS(&limited{ln, make(chan struct{}, maxConnections)}, "", "")
}

// limited closes connections beyond a number, so that nobody can use up the
// memory of the machine without a password.
type limited struct {
	net.Listener
	slots chan struct{}
}

type counted struct {
	net.Conn
	once sync.Once
	free func()
}

func (c *counted) Close() error {
	defer c.once.Do(c.free)
	return c.Conn.Close()
}

func (l *limited) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		select {
		case l.slots <- struct{}{}:
			return &counted{Conn: c, free: func() { <-l.slots }}, nil
		default:
			c.Close()
		}
	}
}

// refusal is an answer for people.
type refusal struct {
	code int
	text string
}

func (r *refusal) Error() string { return r.text }

func refuse(code int, format string, args ...any) error {
	return &refusal{code, fmt.Sprintf(format, args...)}
}

// protect keeps a browser from doing more with an answer than the page needs.
// It loads nothing from elsewhere, has no scripts or styles in the HTML, no
// other page can have it in a frame, and no text becomes HTML by mistake.
func protect(h http.Header) {
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; connect-src 'self'; "+
		"base-uri 'none'; form-action 'none'; frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types 'none'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	protect(w.Header())
	// Uploads can take long, but only with a session. Without one, a body that
	// never ends would hold one of the few connections.
	if r.ContentLength != 0 && !s.sessions.valid(sessionOf(r), time.Now()) {
		http.NewResponseController(w).SetReadDeadline(time.Now().Add(s.patience))
	}
	err := s.answer(w, r)
	if no := (*refusal)(nil); errors.As(err, &no) {
		http.Error(w, no.text, no.code)
	} else if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (s *Server) answer(w http.ResponseWriter, r *http.Request) error {
	if !localName(r.Host) {
		return refuse(http.StatusMisdirectedRequest, "Use the address of the machine, or a local name.")
	}
	path, api := strings.CutPrefix(r.URL.Path, "/api/")
	if !api {
		p, ok := s.pages[r.URL.Path]
		if !ok {
			return refuse(http.StatusNotFound, "There is no such page.")
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			return refuse(http.StatusMethodNotAllowed, "Only GET or HEAD.")
		}
		p.serve(w, r)
		return nil
	}
	route := r.Method + " " + path
	if route == "POST session" {
		return s.logIn(w, r)
	}
	if name, ok := strings.CutPrefix(route, "GET download/"); ok {
		return s.download(w, r, name)
	}
	id := sessionOf(r)
	if !s.sessions.valid(id, time.Now()) {
		return refuse(http.StatusUnauthorized, "There is no session, or it is over. Sign in again.")
	}
	if r.Header.Get(activeHeader) != "" {
		s.sessions.use(id, time.Now())
	}
	switch route {
	case "DELETE session":
		s.sessions.end(id)
		s.closeTerminals(id)
		return nil
	case "GET live":
		return s.showLive(w)
	case "GET terminal":
		return s.openTerminal(w, r, id)
	case "POST run":
		return s.runNew(w, r)
	case "POST compose":
		return s.runProject(w, r)
	case "GET system":
		return s.showSystem(w)
	case "GET crash":
		return s.showCrash(w)
	case "POST key":
		return s.addKey(w, r)
	case "DELETE key":
		return s.removeKey(r)
	case "POST password":
		return s.changePassword(w, r, id)
	case "POST access":
		return s.changeAccess(w, r)
	case "DELETE others":
		s.endOthers(id)
		return nil
	case "PUT update":
		return s.takeUpdate(r)
	case "POST power":
		return s.changePower(w, r)
	case "GET storage":
		return s.showStorage(w)
	case "POST volume", "POST volume/clone", "DELETE volume":
		return s.changeVolume(w, r, route)
	case "POST volume/import":
		return s.importVolume(r)
	case "POST drive":
		return s.changeDrive(w, r)
	case "GET files":
		return s.listFiles(w, r)
	case "GET text":
		return s.showText(w, r)
	case "PUT file":
		return s.upload(r)
	case "DELETE file":
		return s.removeFile(r)
	case "POST folder":
		return s.makeFolder(r)
	case "POST download":
		return s.offer(w, r, id)
	}
	if name, ok := strings.CutPrefix(route, "PUT settings/"); ok {
		return s.changeSettings(w, r, name)
	}
	if name, ok := strings.CutPrefix(route, "DELETE workload/"); ok {
		return s.forget(name)
	}
	if name, ok := strings.CutPrefix(route, "POST terminal/"); ok {
		return s.typeInto(w, r, id, name)
	}
	if name, ok := strings.CutPrefix(route, "POST size/"); ok {
		return s.resize(r, id, name)
	}
	if name, ok := strings.CutPrefix(route, "GET log/"); ok {
		return s.showLog(w, name)
	}
	if rest, ok := strings.CutPrefix(route, "POST workload/"); ok {
		name, action, _ := strings.Cut(rest, "/")
		return s.change(name, action)
	}
	return refuse(http.StatusNotFound, "There is no such call.")
}

func (s *Server) logIn(w http.ResponseWriter, r *http.Request) error {
	from, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return err
	}
	var in struct{ Password string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		return refuse(http.StatusBadRequest, "The request is not valid.")
	}
	if !s.guesses.Allow(from.Addr(), time.Now(), func() bool { return s.sys.Password(in.Password) }) {
		return refuse(http.StatusForbidden, "That is not the password. After ten wrong ones, wait a few seconds before each try.")
	}
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(map[string]string{"session": s.sessions.start(time.Now())})
}

// showLive answers all pages with the same view for a moment. Stamp is when it
// was taken, for the page to turn counters into use.
func (s *Server) showLive(w http.ResponseWriter) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live == nil || time.Since(s.liveAt) > freshFor {
		at := time.Now()
		live, err := s.sys.Live()
		if err != nil {
			return err
		}
		b, err := json.Marshal(struct {
			Stamp int64 `json:"stamp_ms"`
			*status.Live
		}{at.UnixMilli(), live})
		if err != nil {
			return err
		}
		s.live, s.liveAt = b, at
	}
	w.Header().Set("Content-Type", "application/json")
	_, err := w.Write(s.live)
	return err
}

func (s *Server) changed() {
	s.mu.Lock()
	s.live = nil
	s.mu.Unlock()
}

// workload finds one by its exact name. Nothing else gets into a command.
func (s *Server) workload(name string) (*status.Guest, error) {
	live, err := s.sys.Live()
	if err != nil {
		return nil, err
	}
	for _, g := range live.Guests {
		if g.Name == name && !strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r >= 127 }) {
			return g, nil
		}
	}
	return nil, refuse(http.StatusNotFound, "There is no %q any more.", name)
}

func (s *Server) showLog(w http.ResponseWriter, name string) error {
	g, err := s.workload(name)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if !g.Log {
		return nil
	}
	out, err := s.sys.Run("log " + g.Name)
	if err != nil {
		return refuse(http.StatusConflict, "%s", plain(out, err))
	}
	_, err = io.WriteString(w, strings.TrimSuffix(out, "\n"))
	return err
}

func (s *Server) change(name, action string) error {
	defer s.changed()
	g, err := s.workload(name)
	if err != nil {
		return err
	}
	stop := func() error {
		if g.State == "off" {
			return nil
		}
		if out, err := s.sys.Run("kill " + g.Name); err != nil || strings.TrimSpace(out) != "" {
			return refuse(http.StatusConflict, "%s", plain(out, err))
		}
		return nil
	}
	start := func() error {
		out, err := s.sys.Run("start " + g.Name)
		if err != nil || !strings.HasPrefix(out, "Started process ") {
			return refuse(http.StatusConflict, "%s", plain(out, err))
		}
		return nil
	}
	switch {
	case action == "stop":
		return stop()
	case action == "start" && g.State == "running":
		return refuse(http.StatusConflict, "%s runs already.", name)
	case (action == "start" || action == "restart") && g.Settings == nil && !g.Bundled:
		return refuse(http.StatusConflict, "%s has no saved settings, so it cannot start again.", name)
	case action == "start", action == "restart":
		if err := stop(); err != nil {
			return err
		}
		return start()
	}
	return refuse(http.StatusNotFound, "There is no such action.")
}

// plain turns what the shell says into a sentence.
func plain(out string, err error) string {
	out = strings.TrimSpace(strings.TrimPrefix(out, "error: "))
	if out == "" {
		if err != nil {
			return "It did not work: " + err.Error() + "."
		}
		return "It did not work, and Capybara does not say why."
	}
	out = strings.ToUpper(out[:1]) + out[1:]
	if !strings.HasSuffix(out, ".") {
		out += "."
	}
	return out
}
