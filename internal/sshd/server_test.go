package sshd

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/api"
	"github.com/adrianliechti/capybara/internal/console"
	"golang.org/x/crypto/ssh"
)

func TestSessions(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	service := api.New(api.System{})
	check := func(text string) (bool, error) { return text == "right", nil }
	srv := Server{
		HostKey: signer,
		Authenticate: func(addr netip.Addr, text string) bool {
			ok, _, _ := service.Authenticate(addr, text, check)
			return ok
		},
		Console: console.Remote{Run: func(_ context.Context, line, cwd string) (string, string, error) {
			switch line {
			case "cd site":
				return "", cwd + "/site", nil
			case "pwd":
				return cwd + "\n", cwd, nil
			default:
				return "bad command\n", cwd, console.ErrCommand
			}
		}},
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	end := make(chan error, 1)
	go func() { end <- srv.Serve(ctx, ln) }()
	dial := func(text string) (*ssh.Client, error) {
		return ssh.Dial("tcp4", ln.Addr().String(), &ssh.ClientConfig{
			User: "capy", Auth: []ssh.AuthMethod{ssh.Password(text)},
			HostKeyCallback: ssh.FixedHostKey(signer.PublicKey()),
		})
	}
	client, err := dial("right")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	session := func() *ssh.Session {
		t.Helper()
		ch, err := client.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ch.Close() })
		return ch
	}
	if b, err := session().CombinedOutput("pwd\ncd site"); err == nil || !strings.Contains(string(b), "one line") {
		t.Fatalf("%q, %v", b, err)
	}
	if b, err := session().CombinedOutput("unknown"); err == nil || string(b) != "bad command\n" {
		t.Fatalf("%q, %v", b, err)
	}
	sh := session()
	sh.Stdin = strings.NewReader("cd site\npwd\nexit\n")
	var out strings.Builder
	sh.Stdout = &out
	if err := sh.Shell(); err != nil {
		t.Fatal(err)
	}
	if err := sh.Wait(); err != nil || out.String() != "/mnt/main/site\n" {
		t.Fatalf("%q, %v", out.String(), err)
	}
	if b, err := session().CombinedOutput("pwd"); err != nil || string(b) != "/mnt/main\n" {
		t.Fatalf("%q, %v", b, err)
	}
	if err := session().RequestSubsystem("unrecognized"); err == nil {
		t.Fatal("unknown subsystem")
	}
	if conn, err := client.Dial("tcp", "192.0.2.1:80"); err == nil {
		conn.Close()
		t.Fatal("forwarded to LAN")
	}
	// Failed attempts count together, even if an IPv4 address appears
	// in mapped form in one of the protocols.
	for range 9 {
		service.Authenticate(netip.MustParseAddr("::ffff:127.0.0.1"), "wrong", check)
	}
	if c, err := dial("wrong"); err == nil {
		c.Close()
		t.Fatal("accepted incorrect password")
	}
	if ok, wait, _ := service.Authenticate(netip.MustParseAddr("127.0.0.1"), "right", check); ok || wait == 0 {
		t.Fatal("separate password budgets")
	}
	// An idle channel, open shells and an unfinished handshake cannot
	// prevent ssh off. Keep stdin open so the shells wait for input.
	idle, err := net.Dial("tcp4", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	session()
	for range 3 {
		ch := session()
		in, err := ch.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		if err := ch.Shell(); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	select {
	case err := <-end:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown stalled")
	}
}
