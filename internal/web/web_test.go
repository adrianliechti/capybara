package web

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/sshd"
	"github.com/adrianliechti/capybara/internal/status"
)

type fake struct {
	mu       sync.Mutex
	lines    []string
	reply    string
	live     status.Live
	fail     string // the start of a command that does not work
	files    files.FS
	password string
	changes  <-chan sshd.Window
}

func (f *fake) run(line string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lines = append(f.lines, line)
	if f.fail != "" && strings.HasPrefix(line, f.fail) {
		return "error: port 80 is in use\n", nil
	}
	if (strings.HasPrefix(line, "start ") || strings.HasPrefix(line, "timmy run ")) && f.reply == "" {
		return "Started process 3.\n", nil
	}
	return f.reply, nil
}

func echo(ctx context.Context, in io.Reader, out io.Writer) error {
	io.WriteString(out, "ready\n")
	b := make([]byte, 100)
	for {
		n, err := in.Read(b)
		if err != nil {
			return err
		}
		out.Write(bytes.ToUpper(b[:n]))
	}
}

type client struct {
	t       *testing.T
	url     string
	session string
	server  *Server
}

func (c *client) do(method, path, body string) (int, string, http.Header) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.url+path, strings.NewReader(body))
	if c.session != "" {
		req.Header.Set("Authorization", "Session "+c.session)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(b), r.Header
}

func (c *client) logIn() {
	c.t.Helper()
	code, body, _ := c.do("POST", "/api/session", `{"password":"right"}`)
	var out struct{ Session string }
	if err := json.Unmarshal([]byte(body), &out); code != 200 || err != nil || out.Session == "" {
		c.t.Fatal(code, body)
	}
	c.session = out.Session
}

func setup(t *testing.T) (*client, *fake) {
	f := &fake{password: "right", live: status.Live{Guests: []*status.Guest{
		{Name: "db", State: "running", ID: 2, Kind: "container", Log: true, Settings: &status.Settings{}},
		{Name: "app", State: "running", ID: 4, Kind: "process"},
		{Name: "web", State: "off", Kind: "container", Settings: &status.Settings{}},
	}}}
	s := New(System{
		Password:    func(text string) bool { return text == f.password },
		Live:        func() (*status.Live, error) { return &f.live, nil },
		SetPassword: func(text string) error { f.password = text; return nil },
		Update:      func() (any, error) { return map[string]string{"version": "one"}, nil },
		Run:         f.run,
		Storage:     func() (*status.Storage, error) { return &status.Storage{Drives: []status.Drive{{Name: "usb"}}}, nil },
		Files: func(op uintptr, name string, offset uint64, b []byte) (int, error) {
			return f.files(op, name, offset, b)
		},
		Attach: func(ctx context.Context, _ string, in io.Reader, out io.Writer) error {
			return echo(ctx, in, out)
		},
		Enter: func(ctx context.Context, name string, in io.Reader, out io.Writer) error {
			io.WriteString(out, name+"\n")
			return echo(ctx, in, out)
		},
		Shell: func(ctx context.Context, size sshd.Window, changes <-chan sshd.Window, in io.Reader, out io.Writer) error {
			fmt.Fprintf(out, "%dx%d\n", size.Columns, size.Rows)
			f.changes = changes
			return echo(ctx, in, out)
		},
	})
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return &client{t: t, url: srv.URL, server: s}, f
}

func TestAccess(t *testing.T) {
	c, f := setup(t)
	code, body, h := c.do("GET", "/", "")
	if code != 200 || !strings.Contains(body, "app.js") || !strings.Contains(h.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatal(code, h, body)
	}
	for _, p := range []string{"/app.js", "/style.css", "/screen.js", "/terminal.js", "/run.js", "/storage.js", "/cascadia.woff2", "/icon.svg"} {
		if code, body, h := c.do("GET", p, ""); code != 200 || body == "" || h.Get("Content-Type") == "" {
			t.Fatal(p, code)
		}
	}
	for _, p := range []string{"GET /api/live", "GET /api/terminal?open=machine", "GET /api/log/db", "POST /api/workload/db/stop"} {
		method, path, _ := strings.Cut(p, " ")
		if code, _, _ := c.do(method, path, ""); code != http.StatusUnauthorized {
			t.Fatal(p, code)
		}
	}
	if len(f.lines) != 0 {
		t.Fatal("ran a command without a session", f.lines)
	}
	if code, _, _ := c.do("POST", "/api/session", `{"password":"wrong"}`); code != http.StatusForbidden {
		t.Fatal(code)
	}
	c.logIn()
	if code, body, _ := c.do("GET", "/api/live", ""); code != 200 || !strings.Contains(body, `"stamp_ms"`) || !strings.Contains(body, `"name":"db"`) {
		t.Fatal(code, body)
	}
	if code, _, _ := c.do("DELETE", "/api/session", ""); code != 200 {
		t.Fatal(code)
	}
	if code, _, _ := c.do("GET", "/api/live", ""); code != http.StatusUnauthorized {
		t.Fatal("the session goes on", code)
	}
	for range 10 {
		c.do("POST", "/api/session", `{"password":"wrong"}`)
	}
	if code, _, _ := c.do("POST", "/api/session", `{"password":"right"}`); code != http.StatusForbidden {
		t.Fatal("no limit for guesses", code)
	}
	req, _ := http.NewRequest("GET", c.url+"/", nil)
	req.Host = "capybara.example.com"
	if r, err := http.DefaultClient.Do(req); err != nil || r.StatusCode != http.StatusMisdirectedRequest {
		t.Fatal("accepted a name from the Internet", r, err)
	}
}

// Nobody can hold a connection without a session by sending slowly.
func TestSlowStranger(t *testing.T) {
	s := New(System{Password: func(string) bool { return false }})
	s.patience = 100 * time.Millisecond
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	for _, path := range []string{"/api/session", "/api/live", "/"} {
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Length: 100\r\n\r\n{", path)
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, err := io.Copy(io.Discard, c); err != nil {
			t.Errorf("%s: the connection stays open: %v", path, err)
		}
	}
}

func TestSessionsEnd(t *testing.T) {
	var s sessions
	now := time.Unix(1000, 0)
	id := s.start(now)
	if !s.valid(id, now.Add(idleSession)) || s.valid(id, now.Add(2*idleSession+time.Second)) || s.valid("", now) {
		t.Fatal("wrong end of an idle session")
	}
	s.use(id, now.Add(idleSession))
	if !s.valid(id, now.Add(2*idleSession)) {
		t.Fatal("ended a session in use")
	}
	for at := time.Duration(0); at <= longSession; at += idleSession {
		s.use(id, now.Add(at))
	}
	if s.valid(id, now.Add(longSession+time.Second)) {
		t.Fatal("a session in use never ends")
	}
	id = s.start(now)
	for range maxSessions {
		now = now.Add(time.Second)
		s.start(now)
	}
	if s.valid(id, now) || len(s.open) != maxSessions {
		t.Fatal("kept too many sessions", len(s.open))
	}
}

func TestChange(t *testing.T) {
	c, f := setup(t)
	c.logIn()
	for _, test := range []struct {
		path string
		code int
		want string
	}{
		{"db/stop", 200, "kill db"},
		{"db/restart", 200, "kill db,start db"},
		{"db/start", 409, ""},
		{"web/start", 200, "start web"},
		{"web/stop", 200, ""},
		{"app/restart", 409, ""}, // nothing could start it again
		{"app/remove", 404, ""},
		{"other/stop", 404, ""},
		{"db%20web/stop", 404, ""},
	} {
		f.lines = nil
		code, body, _ := c.do("POST", "/api/workload/"+test.path, "")
		if got := strings.Join(f.lines, ","); code != test.code || got != test.want {
			t.Errorf("%s: %d %q %q", test.path, code, got, body)
		}
	}
	f.reply = "error: disk full\n"
	if code, body, _ := c.do("POST", "/api/workload/web/start", ""); code != 409 || body != "Disk full.\n" {
		t.Error(code, body)
	}
}

func TestTerminal(t *testing.T) {
	c, f := setup(t)
	c.logIn()
	open := func(query string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", c.url+"/api/terminal?"+query, nil)
		req.Header.Set("Authorization", "Session "+c.session)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Body.Close() })
		return r, r.Header.Get("Terminal")
	}
	for query, want := range map[string]string{"open=console&name=db": "ready\r\n", "open=shell&name=db": "db\r\nready\r\n", "open=machine&columns=100&rows=9999": "100x120\r\nready\r\n"} {
		r, id := open(query)
		b := make([]byte, len(want))
		if _, err := io.ReadFull(r.Body, b); err != nil || string(b) != want {
			t.Fatalf("%s: %q %v", query, b, err)
		}
		if code, body, _ := c.do("POST", "/api/terminal/"+id, "hello"); code != 200 {
			t.Fatal(code, body)
		}
		if _, err := io.ReadFull(r.Body, b[:5]); err != nil || string(b[:5]) != "HELLO" {
			t.Fatalf("%s: %q %v", query, b[:5], err)
		}
		other := client{t: t, url: c.url}
		other.logIn()
		if code, _, _ := other.do("POST", "/api/terminal/"+id, "x"); code != 404 {
			t.Fatal("typed into the terminal of another session", code)
		}
		// Only the last size counts, if there are several at once.
		for _, size := range []string{"columns=90&rows=30", "columns=1&rows=40"} {
			if code, _, _ := c.do("POST", "/api/size/"+id+"?"+size, ""); code != 200 {
				t.Fatal("did not take the size", code)
			}
		}
		if code, _, _ := other.do("POST", "/api/size/"+id, ""); code != 404 {
			t.Fatal("resized the terminal of another session", code)
		}
		if strings.HasPrefix(query, "open=machine") {
			if size := <-f.changes; size.Columns != 20 || size.Rows != 40 || len(f.changes) != 0 {
				t.Fatal(size)
			}
		}
	}
	for _, query := range []string{"open=shell&name=app", "open=console&name=web", "open=console&name=other", "open=other"} {
		if r, _ := open(query); r.StatusCode < 400 {
			t.Fatal(query, r.StatusCode)
		}
	}
	// Signing out ends the terminals of the session.
	r, _ := open("open=machine")
	c.do("DELETE", "/api/session", "")
	done := make(chan bool)
	go func() { io.Copy(io.Discard, r.Body); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the terminal stays open")
	}
}

// The page asks for the state and shows output without anybody there.
func TestIdleTerminal(t *testing.T) {
	c, _ := setup(t)
	c.server.recheck = 20 * time.Millisecond
	c.logIn()
	req, _ := http.NewRequest("GET", c.url+"/api/terminal?open=console&name=db", nil)
	req.Header.Set("Authorization", "Session "+c.session)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if _, err := io.ReadFull(r.Body, make([]byte, len("ready\r\n"))); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool)
	go func() { io.Copy(io.Discard, r.Body); close(done) }()
	age := func(by time.Duration) {
		c.server.sessions.mu.Lock()
		defer c.server.sessions.mu.Unlock()
		for _, o := range c.server.sessions.open {
			o.used = o.used.Add(-by)
		}
	}
	live := func(active bool) int {
		req, _ := http.NewRequest("GET", c.url+"/api/live", nil)
		req.Header.Set("Authorization", "Session "+c.session)
		if active {
			req.Header.Set(activeHeader, "yes")
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	age(40 * time.Minute)
	if code := live(true); code != 200 {
		t.Fatal(code)
	}
	age(40 * time.Minute) // since somebody did something
	if code := live(false); code != 200 {
		t.Fatal(code)
	}
	select {
	case <-done:
		t.Fatal("the terminal ended before its session")
	case <-time.After(100 * time.Millisecond):
	}
	age(40 * time.Minute)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the terminal goes on without its session")
	}
	if code := live(true); code != http.StatusUnauthorized {
		t.Fatal("the session goes on", code)
	}
}

func TestCertificate(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c, err := Certificate(key, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := Certificate(key, c, now.AddDate(1, 0, 0)); err != nil || !bytes.Equal(c, again) {
		t.Fatal("changed a good certificate", err)
	}
	if later, err := Certificate(key, c, now.AddDate(11, 0, 0)); err != nil || bytes.Equal(c, later) {
		t.Fatal("kept one that is over", err)
	}
	if print := Fingerprint(c); len(print) != 95 {
		t.Fatal(print)
	}
}

func TestScreen(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("needs Node.js")
	}
	if out, err := exec.Command(node, "--test", "testdata/screen.test.mjs").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
