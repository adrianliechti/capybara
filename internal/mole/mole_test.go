package mole

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"errors"
	"io"
	"maps"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/console"
	"github.com/adrianliechti/capybara/internal/mole/moletest"
	"github.com/adrianliechti/capybara/internal/sshd"
	"golang.org/x/crypto/ssh"
)

func dial(ctx context.Context, network, address string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, address)
}

func start(t *testing.T) *moletest.Controller {
	t.Helper()
	c := moletest.Start("127.0.0.1")
	t.Cleanup(c.Close)
	return c
}

func join(t *testing.T, c *moletest.Controller) *Identity {
	t.Helper()
	id, err := Join(t.Context(), dial, nil, c.URL, c.Token, c.CA)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type running struct {
	*Agent
	stop  context.CancelFunc
	ended chan error
	saved chan []byte
	mu    sync.Mutex
	texts []string

	offered, target atomic.Value
	asked           atomic.Int64
}

func (r *running) said() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.texts, "\n")
}

func run(t *testing.T, id *Identity) *running {
	t.Helper()
	r := &running{ended: make(chan error, 1), saved: make(chan []byte, 10)}
	r.offered.Store("")
	say := func(s string) { r.mu.Lock(); r.texts = append(r.texts, s); r.mu.Unlock() }
	r.Agent = &Agent{Identity: id, Dial: dial, Name: "box", Version: "capybara", Facts: map[string]string{"a": "b"}, Status: say, Audit: say, every: 20 * time.Millisecond,
		Ports: func() ([]Port, error) { return ParsePorts(r.offered.Load().(string)) },
		Open: func(ctx context.Context, port int) (net.Conn, error) {
			r.asked.Store(int64(port))
			return dial(ctx, "tcp4", r.target.Load().(string))
		},
		Save: func(id *Identity) error { r.saved <- id.Certificate; return nil },
		Serve: func(ctx context.Context, c net.Conn, host ssh.Signer, user string, key ssh.PublicKey) {
			srv := sshd.Server{HostKey: host, Console: console.Remote{Run: func(_ context.Context, line, dir string) (string, string, error) {
				return "ran " + line + "\n", dir, nil
			}}}
			srv.Relay(ctx, c, user, key)
		}}
	ctx, cancel := context.WithCancel(t.Context())
	r.stop = cancel
	go func() { r.ended <- r.Run(ctx) }()
	return r
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no " + what)
		}
	}
}

func becomes(t *testing.T, c *moletest.Controller, g *moletest.Grant, want string) {
	t.Helper()
	until(t, want, func() bool { state, _ := c.State(g); return state == want })
}

func TestJoin(t *testing.T) {
	c := start(t)
	token := c.Token
	if _, err := Join(t.Context(), dial, nil, c.URL, strings.Repeat("0", 64), c.CA); !errors.Is(err, ErrRejected) {
		t.Fatal(err)
	}
	if _, err := Join(t.Context(), dial, x509.NewCertPool(), c.URL, token, nil); err == nil || errors.Is(err, ErrRejected) {
		t.Fatal("trusted an unknown authority: ", err)
	}
	for _, url := range []string{"http://127.0.0.1", "https://", "https://a/b", "https://u@a", "a"} {
		if _, err := Join(t.Context(), dial, nil, url, token, c.CA); err == nil {
			t.Fatal("accepted " + url)
		}
	}
	id := join(t, c)
	if _, err := Join(t.Context(), dial, nil, c.URL, token, c.CA); !errors.Is(err, ErrRejected) {
		t.Fatal("used a token twice")
	}
	lines, err := id.Lines()
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range lines {
		if len("write "+Files[i]+" "+line) > 1024 {
			t.Errorf("%s is too long for the shell: %d", Files[i], len(line))
		}
	}
	again, err := Parse(lines)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := id.HostKey()
	b, _ := again.HostKey()
	if again.URL != c.URL || !again.Key.Equal(id.Key) || !bytes.Equal(a.PublicKey().Marshal(), b.PublicKey().Marshal()) {
		t.Fatal("the identity changed")
	}
	if bytes.Contains(a.PublicKey().Marshal(), id.Key.Public().(ed25519.PublicKey)) {
		t.Fatal("the host key is the machine's key")
	}
	other, _ := join(t, start(t)).Lines()
	for i := range lines {
		for _, bad := range []string{"", "x", "AAAA"} {
			broken := lines
			broken[i] = bad
			if _, err := Parse(broken); err == nil {
				t.Errorf("accepted %s with %q", Files[i], bad)
			}
		}
	}
	lines[2] = other[2]
	if _, err := Parse(lines); err == nil {
		t.Error("accepted another key")
	}

	// Without a CA it is the console that enrolls, with a public certificate.
	public := start(t)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(public.CA)
	id, err = Join(t.Context(), dial, roots, public.URL+"/", public.Token, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := run(t, id)
	until(t, "connection", func() bool { return strings.Contains(r.said(), "Connected") })

	wrong := start(t)
	wrong.Kind = "windows"
	if _, err := Join(t.Context(), dial, nil, wrong.URL, wrong.Token, wrong.CA); !errors.Is(err, ErrRejected) || !strings.Contains(err.Error(), "for Linux") {
		t.Fatal(err)
	}
}

func TestSessions(t *testing.T) {
	c := start(t)
	r := run(t, join(t, c))
	g := c.Add(c.NewGrant(time.Hour))
	becomes(t, c, g, "active")
	beat, facts, _ := c.Beat()
	services := beat["services"].([]any)
	if beat["kind"] != "linux" || beat["hostname"] != "box" || facts == nil || len(services) != 1 || services[0].(map[string]any)["shell"].(map[string]any)["profile"] != "administrator" {
		t.Fatal(beat)
	}
	conn, err := c.SSH(g, "", nil, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	s, err := conn.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := s.Output("hello"); err != nil || string(out) != "ran hello\n" {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := conn.Dial("tcp", "127.0.0.1:80"); err == nil {
		t.Fatal("reached a port")
	}
	stranger := c.NewGrant(time.Hour)
	if _, err := c.SSH(g, "", stranger.Signer, 5*time.Second); err == nil || !strings.Contains(err.Error(), "unable to authenticate") {
		t.Fatal("another key: ", err)
	}
	if _, err := c.SSH(g, "root", nil, 5*time.Second); err == nil || !strings.Contains(err.Error(), "unable to authenticate") {
		t.Fatal("another user: ", err)
	}

	// The end of a grant is the end of its sessions, and it stays that way.
	c.Revoke(g)
	if err := conn.Wait(); err == nil {
		t.Fatal("no end")
	}
	becomes(t, c, g, "cleaned")
	g.Revoke, g.State = false, ""
	becomes(t, c, g, "cleaned")
	if _, err := c.Connect(g, 200*time.Millisecond); err == nil {
		t.Fatal("a grant came back")
	}
	if said := r.said(); !strings.Contains(said, "Connected to "+c.URL) || !strings.Contains(said, `"ada@example.com" connected`) || !strings.Contains(said, `"ada@example.com" has no access`) {
		t.Fatal(said)
	}

	short := c.Add(c.NewGrant(1500 * time.Millisecond))
	becomes(t, c, short, "active")
	conn, err = c.SSH(short, "", nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	conn.Wait()
	if time.Since(begin) > 3*time.Second {
		t.Fatal("it went on after its end")
	}
	becomes(t, c, short, "cleaned")

	last := c.Add(c.NewGrant(time.Hour))
	becomes(t, c, last, "active")
	if conn, err = c.SSH(last, "", nil, time.Second); err != nil {
		t.Fatal(err)
	}
	c.Unenroll()
	select {
	case err := <-r.ended:
		if !errors.Is(err, ErrUnenrolled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("it stayed")
	}
	if conn.Wait() == nil {
		t.Fatal("a session outlived the enrollment")
	}
}

// Capybara must not give a root shell to who asked for less.
func TestOnlyRoot(t *testing.T) {
	c := start(t)
	run(t, join(t, c))
	for name, change := range map[string]func(map[string]any){
		"standard": func(g map[string]any) { g["profile"] = "standard" },
		"tcp":      func(g map[string]any) { g["kind"], g["port"], g["profile"] = "tcp", 22, "connect" },
		"options":  func(g map[string]any) { g["public_key"] = `command="x" ` + g["public_key"].(string) },
		"user":     func(g map[string]any) { g["username"] = "root" },
	} {
		g := c.NewGrant(time.Hour)
		change(g.Claims)
		c.Add(g)
		becomes(t, c, g, "cleaned")
		if _, problem := c.State(g); problem == "" {
			t.Errorf("%s: no reason", name)
		}
		if _, err := c.Connect(g, 100*time.Millisecond); err == nil {
			t.Errorf("%s: connected", name)
		}
	}
	changed := c.Add(c.NewGrant(time.Hour))
	becomes(t, c, changed, "active")
	other := maps.Clone(changed.Claims)
	other["public_key"] = c.NewGrant(time.Hour).Claims["public_key"]
	g := &moletest.Grant{Claims: other, Signer: changed.Signer}
	c.Add(g)
	becomes(t, c, g, "cleaned")
}

func TestTunnels(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { io.CopyN(c, c, 3<<20); c.Close() }()
		}
	}()
	c := start(t)
	r := run(t, join(t, c))
	early := c.Add(c.NewTunnel(5432, time.Hour))
	becomes(t, c, early, "cleaned")
	if _, problem := c.State(early); problem != errPort.Error() {
		t.Fatal(problem)
	}
	r.offered.Store("8080=My shop\n5432\n")
	until(t, "services", func() bool { beat, _, _ := c.Beat(); return len(beat["services"].([]any)) == 3 })
	beat, _, _ := c.Beat()
	shop := beat["services"].([]any)[1].(map[string]any)
	if port := shop["port"].(map[string]any); shop["name"] != "My shop" || shop["id"] != "tcp:8080" || port["protocol"] != "tcp" || port["number"] != 8080.0 || shop["shell"] != nil {
		t.Fatal(shop)
	}
	g := c.Add(c.NewTunnel(8080, time.Hour))
	db := c.Add(c.NewTunnel(5432, time.Hour))
	becomes(t, c, g, "active")
	becomes(t, c, db, "active")
	r.target.Store(ln.Addr().String())
	var all sync.WaitGroup
	for range 12 {
		all.Go(func() {
			conn, err := c.Connect(g, 10*time.Second)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			want := make([]byte, 3<<20)
			for i := range want {
				want[i] = byte(i * 7 >> 3)
			}
			go conn.Write(want)
			if got, _ := io.ReadAll(conn); !bytes.Equal(got, want) {
				t.Errorf("%d bytes came back", len(got))
			}
		})
	}
	all.Wait()
	if got := r.asked.Load(); got != 8080 {
		t.Fatal("connected to port ", got)
	}
	if n := strings.Count(r.said(), "uses TCP port 8080"); n != 1 {
		t.Fatal(n, " lines in the log")
	}
	// Taking a port away ends what uses it, and nothing else.
	conn, err := c.Connect(g, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	r.offered.Store("5432")
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("still open: ", err)
	}
	becomes(t, c, g, "cleaned")
	if state, _ := c.State(db); state != "active" {
		t.Fatal(state)
	}
	if _, err := c.SSH(db, "", nil, 5*time.Second); err == nil {
		t.Fatal("a shell with a grant for a port")
	}
	r.offered.Store("nonsense")
	becomes(t, c, db, "cleaned")
}

func TestVerify(t *testing.T) {
	c := start(t)
	now := time.Now()
	pub := c.Sign.Public().(ed25519.PublicKey)
	g := c.NewGrant(time.Hour).Claims
	good := c.Seal(g)
	if _, err := verify(good, c.Resource, pub, now); err != nil {
		t.Fatal(err)
	}
	if _, err := verify(good, moletest.ID(), pub, now); err == nil {
		t.Error("accepted for another machine")
	}
	parts := strings.Split(good, ".")
	eddsa := map[string]any{"alg": "EdDSA"}
	claims := func(change func(c, g map[string]any)) string {
		g := maps.Clone(g)
		expires, _ := time.Parse(time.RFC3339Nano, g["expires_at"].(string))
		all := map[string]any{"grant": g, "iss": "mole", "sub": g["owner"], "aud": c.Resource, "exp": expires.Unix(), "jti": g["id"]}
		change(all, g)
		return moletest.Token(c.Sign, eddsa, all)
	}
	if _, err := verify(claims(func(_, _ map[string]any) {}), c.Resource, pub, now); err != nil {
		t.Fatal("a single audience: ", err)
	}
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339Nano) }
	for name, token := range map[string]string{
		"empty":     "",
		"none":      moletest.Token(c.Sign, map[string]any{"alg": "none"}, map[string]any{"grant": g}),
		"unsigned":  parts[0] + "." + parts[1] + ".",
		"swapped":   parts[0] + "." + strings.Split(c.Seal(c.NewGrant(time.Hour).Claims), ".")[1] + "." + parts[2],
		"other key": moletest.Token(ed25519.NewKeyFromSeed(make([]byte, 32)), eddsa, map[string]any{"grant": g}),
		"issuer":    claims(func(c, _ map[string]any) { c["iss"] = "x" }),
		"subject":   claims(func(c, _ map[string]any) { c["sub"] = "x" }),
		"id":        claims(func(c, _ map[string]any) { c["jti"] = moletest.ID() }),
		"expiry":    claims(func(c, _ map[string]any) { c["exp"] = 1 }),
		"resource":  claims(func(_, g map[string]any) { g["resource_id"] = moletest.ID() }),
		"agent":     claims(func(_, g map[string]any) { g["agent_id"] = moletest.ID() }),
		"short id":  claims(func(c, g map[string]any) { c["jti"], g["id"] = "ab", "ab" }),
		"too long":  claims(func(_, g map[string]any) { g["created_at"] = at(-time.Minute) }),
		"future":    claims(func(_, g map[string]any) { g["created_at"] = at(time.Minute) }),
	} {
		if _, err := verify(token, c.Resource, pub, now); err == nil {
			t.Errorf("accepted: %s", name)
		}
	}
}

func TestRenewal(t *testing.T) {
	for name, life := range map[string]time.Duration{"soon": time.Hour, "late": -24 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			c := start(t)
			c.Lifetime = life
			id := join(t, c)
			old := id.Certificate
			r := run(t, id)
			select {
			case fresh := <-r.saved:
				if bytes.Equal(fresh, old) {
					t.Fatal("the same certificate")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no renewal: ", r.said())
			}
			g := c.Add(c.NewGrant(time.Hour))
			becomes(t, c, g, "active")
			if _, _, n := c.Beat(); n != 1 {
				t.Fatal(n, " renewals")
			}
		})
	}
	c := start(t)
	c.Lifetime = -8 * 24 * time.Hour
	if err := <-run(t, join(t, c)).ended; !errors.Is(err, ErrExpired) {
		t.Fatal(err)
	}
}

func TestReconnect(t *testing.T) {
	c := start(t)
	id := join(t, c)
	fail := make(chan bool, 1)
	r := &running{}
	agent := &Agent{Identity: id, Name: "box", every: 10 * time.Millisecond, Audit: func(string) {}, Save: func(*Identity) error { return nil },
		Status: func(s string) { r.mu.Lock(); r.texts = append(r.texts, s); r.mu.Unlock() },
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			select {
			case fail <- true:
				return nil, io.ErrUnexpectedEOF
			default:
				return dial(ctx, network, address)
			}
		}}
	go agent.Run(t.Context())
	until(t, "connection", func() bool { return strings.Contains(r.said(), "Connected") })
	if said := r.said(); said != "No connection to "+c.URL+": unexpected EOF\nConnected to "+c.URL {
		t.Fatal(said)
	}
}
