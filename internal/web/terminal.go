package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/adrianliechti/capybara/internal/console"
	"github.com/adrianliechti/capybara/internal/sshd"
)

// A terminal is one answer that goes on for as long as somebody looks. What
// they type comes in requests of its own, which name the terminal. It ends with
// the answer.
type terminal struct {
	session string
	in      *io.PipeWriter
	mu      sync.Mutex // one piece of input after the other
	stop    context.CancelFunc
	changes chan sshd.Window // the last size that the shell does not know yet
}

func sizeOf(r *http.Request) sshd.Window {
	q := r.URL.Query()
	size := func(key string, low, high, normal int) uint32 {
		n, err := strconv.Atoi(q.Get(key))
		if err != nil {
			n = normal
		}
		return uint32(min(max(n, low), high))
	}
	return sshd.Window{Columns: size("columns", 20, 300, 80), Rows: size("rows", 5, 120, 24)}
}

const (
	terminalHeader = "Terminal"
	maxInput       = 64 << 10
	writePatience  = 30 * time.Second // with a browser that takes nothing
)

func (s *Server) openTerminal(w http.ResponseWriter, r *http.Request, session string) error {
	q := r.URL.Query()
	changes := make(chan sshd.Window, 1)
	var run func(context.Context, io.Reader, io.Writer) error
	name := q.Get("name")
	switch q.Get("open") {
	case "console", "shell":
		g, err := s.workload(name)
		if err != nil {
			return err
		}
		if g.State != "running" {
			return refuse(http.StatusConflict, "%s does not run.", name)
		}
		if q.Get("open") == "console" {
			run = func(ctx context.Context, in io.Reader, out io.Writer) error {
				return s.sys.Attach(ctx, g.Name, in, out)
			}
			break
		}
		if g.Kind != "container" {
			return refuse(http.StatusConflict, "Only a container can have another shell. Use the console of %s.", name)
		}
		run = func(ctx context.Context, in io.Reader, out io.Writer) error {
			return s.sys.Enter(ctx, g.Name, in, out)
		}
	case "machine":
		run = func(ctx context.Context, in io.Reader, out io.Writer) error {
			return s.sys.Shell(ctx, sizeOf(r), changes, in, out)
		}
	default:
		return refuse(http.StatusBadRequest, "There is no such terminal.")
	}

	ctx, stop := context.WithCancel(r.Context())
	defer stop()
	in, typed := io.Pipe()
	// A reader or writer that waits for the other side ends with the answer.
	defer context.AfterFunc(ctx, func() { in.CloseWithError(io.EOF); typed.Close() })()
	defer in.Close()
	var number [16]byte
	rand.Read(number[:])
	id := base64.RawURLEncoding.EncodeToString(number[:])
	t := &terminal{session: session, in: typed, stop: stop, changes: changes}
	s.mu.Lock()
	if len(s.terminals) >= maxTerminals {
		s.mu.Unlock()
		return refuse(http.StatusServiceUnavailable, "Too many terminals are open. Close one first.")
	}
	s.terminals[id] = t
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.terminals, id)
		s.mu.Unlock()
		s.changed()
	}()

	go s.watchSession(ctx, session, stop)

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set(terminalHeader, id)
	out := &flusher{w: w, c: http.NewResponseController(w)}
	w.WriteHeader(http.StatusOK)
	if err := out.c.Flush(); err != nil {
		return nil
	}
	err := run(ctx, in, console.TerminalOutput(out)) // a program without a terminal ends lines with a newline alone
	var status console.ExitStatus
	if err != nil && ctx.Err() == nil && !errors.As(err, &status) && !errors.Is(err, console.ErrCommand) && !errors.Is(err, io.EOF) {
		io.WriteString(out, "\r\n"+err.Error()+"\r\n")
	}
	return nil // the answer has begun, so an error cannot change it
}

// watchSession ends a terminal with its session. The answer began while the
// session was good, and nothing else asks again.
func (s *Server) watchSession(ctx context.Context, session string, stop context.CancelFunc) {
	tick := time.NewTicker(s.recheck)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !s.sessions.valid(session, time.Now()) {
				stop()
				return
			}
		}
	}
}

type flusher struct {
	w http.ResponseWriter
	c *http.ResponseController
}

func (f *flusher) Write(b []byte) (int, error) {
	f.c.SetWriteDeadline(time.Now().Add(writePatience))
	n, err := f.w.Write(b)
	if err == nil {
		err = f.c.Flush()
	}
	f.c.SetWriteDeadline(time.Time{})
	return n, err
}

func (s *Server) typeInto(w http.ResponseWriter, r *http.Request, session, id string) error {
	s.mu.Lock()
	t := s.terminals[id]
	s.mu.Unlock()
	if t == nil || t.session != session {
		return refuse(http.StatusNotFound, "This terminal is closed.")
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxInput))
	if err != nil {
		return refuse(http.StatusRequestEntityTooLarge, "That is too much at once.")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, err := t.in.Write(b); err != nil {
		return refuse(http.StatusNotFound, "This terminal is closed.")
	}
	return nil
}

// resize follows the window of the browser.
func (s *Server) resize(r *http.Request, session, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.terminals[id]
	if t == nil || t.session != session {
		return refuse(http.StatusNotFound, "This terminal is closed.")
	}
	select {
	case <-t.changes: // an older one that nobody took
	default:
	}
	t.changes <- sizeOf(r)
	return nil
}

func (s *Server) closeTerminals(session string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.terminals {
		if t.session == session {
			t.stop()
		}
	}
}
