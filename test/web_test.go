//go:build integration

package test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/status"
)

// The web console is off until somebody turns it on, and has the certificate
// whose fingerprint the machine shows.
func TestWeb(t *testing.T) {
	if os.Getenv("NETWORK") != "on" {
		t.Skip("needs a network")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "16384")
	port := freePort(t)
	forward := fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:8443", port)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", forward, 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	const off = "The web console is off. Start it with web on.\n"
	m.expect("web", off)
	m.expect("web on", "The machine has no password yet. Choose one with the command password.\n")
	m.choose(secret)
	m.expect("web", off)
	print := func() string {
		t.Helper()
		m.send("web on")
		m.until(prompt)
		text := regexp.MustCompile("([0-9A-F]{2}:){31}[0-9A-F]{2}").FindString(waitCommand(t, m, "web", "https://"))
		if text == "" {
			t.Fatal("no fingerprint")
		}
		return strings.ReplaceAll(text, ":", "")
	}
	want := print()

	client := &http.Client{Transport: &http.Transport{ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, // the fingerprint decides
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if sum := sha256.Sum256(raw[0]); !strings.EqualFold(hex.EncodeToString(sum[:]), want) {
				return errors.New("wrong certificate")
			}
			return nil
		},
	}}}
	session := ""
	do := func(method, path, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, fmt.Sprintf("https://127.0.0.1:%d/%s", port, path), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Session "+session)
		r, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Body.Close() })
		return r
	}
	text := func(r *http.Response) string {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if out := text(do("GET", "", "")); !strings.Contains(out, "app.js") {
		t.Fatal(out)
	}
	if r := do("GET", "api/live", ""); r.StatusCode != 401 {
		t.Fatal(r.Status)
	}
	if r := do("POST", "api/session", `{"password":"wrong"}`); r.StatusCode != 403 {
		t.Fatal(r.Status)
	}
	signIn := func() {
		t.Helper()
		var in struct{ Session string }
		if out := text(do("POST", "api/session", `{"password":"`+secret+`"}`)); json.Unmarshal([]byte(out), &in) != nil || in.Session == "" {
			t.Fatal(out)
		}
		session = in.Session
	}
	signIn()
	var live status.Live
	if err := json.Unmarshal([]byte(text(do("GET", "api/live", ""))), &live); err != nil {
		t.Fatal(err)
	}
	if live.Machine.Network.Address != "10.0.2.15" || live.Machine.CPUs < 1 || live.Total == 0 || live.Free == 0 || len(live.Guests) != 0 {
		t.Fatalf("%+v", live)
	}

	// The shell, whose answer goes on while others come and go.
	r := do("GET", "api/terminal?open=machine", "")
	id, out := r.Header.Get("Terminal"), bufio.NewReader(r.Body)
	until := func(end string) string {
		t.Helper()
		var b []byte
		for !bytes.HasSuffix(b, []byte(end)) {
			c, err := out.ReadByte()
			if err != nil {
				t.Fatalf("%q %v", b, err)
			}
			b = append(b, c)
		}
		return string(b)
	}
	until(prompt)
	for _, line := range []string{"mkdir site", "cd site"} {
		if r := do("POST", "api/terminal/"+id, line+"\r"); r.StatusCode != 200 {
			t.Fatal(r.Status)
		}
		until("> ")
	}
	do("POST", "api/terminal/"+id, "pwd\r")
	if got := until("site> "); !strings.Contains(got, "/site\r\n") {
		t.Fatalf("%q", got)
	}
	// The keys of the machine stay out of reach.
	do("POST", "api/terminal/"+id, "cat /web.key\r")
	if got := until("site> "); strings.Contains(got, "MHc") || !strings.Contains(got, "error") {
		t.Fatalf("%q", got)
	}

	// Off means off, also for who is signed in. The certificate stays.
	m.send("web off")
	m.until(prompt)
	if b, err := io.ReadAll(out); err == nil && len(b) > 1000 {
		t.Fatalf("%q", b)
	}
	m.expect("web", off)
	client.CloseIdleConnections()
	if again := print(); again != want {
		t.Fatal("the certificate changed")
	}
	if r := do("GET", "api/live", ""); r.StatusCode != 401 {
		t.Fatal("the session goes on", r.Status)
	}
	signIn()

	// A new password ends every session of the old one.
	m.choose(another2)
	client.CloseIdleConnections()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		req, _ := http.NewRequest("GET", fmt.Sprintf("https://127.0.0.1:%d/api/live", port), nil)
		req.Header.Set("Authorization", "Session "+session)
		if r, err := client.Do(req); err == nil {
			r.Body.Close()
			if r.StatusCode == 401 {
				break
			}
			t.Fatal("the old session goes on", r.Status)
		}
		if time.Now().After(deadline) {
			t.Fatal("the console did not come back")
		}
	}
	m.send("poweroff")
}

const another2 = "a different one, please"
