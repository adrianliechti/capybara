package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/adrianliechti/capybara/internal/console"
)

func server(t *testing.T, h http.HandlerFunc) *client {
	s := httptest.NewUnstartedServer(h)
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.EnableHTTP2 = true
	s.StartTLS()
	t.Cleanup(s.Close)
	sum := sha256.Sum256(s.Certificate().Raw)
	return newClient(strings.TrimPrefix(s.URL, "https://"), hex.EncodeToString(sum[:]), "session")
}

func TestPinnedServer(t *testing.T) {
	requests := 0
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("Authorization") != "Session session" {
			t.Error("no session")
		}
		io.WriteString(w, "hello")
	})
	if got, err := c.text("GET", "/", ""); err != nil || got != "hello" {
		t.Fatal(got, err)
	}
	// Another certificate must not even see the session or a password.
	c = newClient(strings.TrimPrefix(c.base, "https://"), strings.Repeat("0", 64), "session")
	if _, err := c.text("GET", "/", ""); err == nil || !strings.Contains(err.Error(), "another certificate") {
		t.Fatal(err)
	}
	if err := c.logIn(t.Context(), "password"); err == nil || requests != 1 {
		t.Fatal(requests, err)
	}
}

// A login, commands with its session, and what happens when that is over.
func TestLogin(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("CAPYBARA", "")
	const right = "correct horse"
	sessions, count := map[string]bool{}, 0
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.Header.Get("Authorization"), "Session ")
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/session":
			var in struct {
				Password string
				Program  bool
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || !in.Program || in.Password != right {
				http.Error(w, "This is not the password of this machine.", http.StatusUnauthorized)
				return
			}
			count++
			sessions[strconv.Itoa(count)] = true
			fmt.Fprintf(w, `{"session":"%d"}`, count)
		case !sessions[id]:
			http.Error(w, "Log in again.", http.StatusUnauthorized)
		case r.Method == "DELETE":
			delete(sessions, id)
		case r.URL.Path == "/v1/guests":
			io.WriteString(w, "[]")
		}
	})
	print, err := printOf(strings.TrimPrefix(c.base, "https://"))
	if err != nil {
		t.Fatal(err)
	}
	try := func(want string, args ...string) {
		t.Helper()
		if err := run(args); want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatalf("capy %v: %v, want %q", args, err, want)
		}
	}
	try("log in first", "guests")
	try("which machine", "login")
	t.Setenv("CAPYBARA_PASSWORD", "wrong horse")
	try("another certificate", "login", c.base, strings.Repeat("00", 32))
	try("64 hexadecimal", "login", c.base, "1234")
	try("not the password", "login", c.base, showPrint(print))
	try("log in first", "guests")
	t.Setenv("CAPYBARA_PASSWORD", right)
	try("", "login", c.base, showPrint(print))
	t.Setenv("CAPYBARA_PASSWORD", "")
	try("", "guests")
	try("", "guests")
	if count != 1 {
		t.Fatal(count, "logins")
	}
	file := filepath.Join(must(os.UserConfigDir())(t), "capybara", "machines.json")
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	if b, _ := os.ReadFile(file); bytes.Contains(b, []byte(right)) {
		t.Fatal("keeps the password")
	}
	clear(sessions) // the machine started again
	t.Setenv("CAPYBARA_PASSWORD", right)
	try("", "guests")
	t.Setenv("CAPYBARA_PASSWORD", "")
	try("", "guests")
	if count != 2 {
		t.Fatal(count, "logins")
	}
	try("", "logout")
	if len(sessions) != 0 {
		t.Fatal("the session goes on")
	}
	t.Setenv("CAPYBARA", "10.0.0.9")
	try("log in first: capy login 10.0.0.9:8443", "guests")
}

func must[T any](v T, err error) func(t *testing.T) T {
	return func(t *testing.T) T {
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func TestHostPort(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.20": "192.168.1.20:8443", "https://192.168.1.20:8443": "192.168.1.20:8443", "https://Box.local/": "box.local:8443",
		"box:9443": "box:9443", "[fe80::1]": "[fe80::1]:8443",
		"": "", "http://box": "", "https://box/x": "", "https://box:8443#token": "", "https://me@box": "",
	} {
		if got, err := hostPort(in); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
}

func TestConsole(t *testing.T) {
	typed := make(chan string, 1)
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST":
			b, _ := io.ReadAll(r.Body)
			typed <- string(b)
		case strings.HasSuffix(r.URL.Path, "/console") && r.URL.Query().Get("from") == "0":
			w.Header().Set("Next", "5")
			io.WriteString(w, "login")
		case strings.HasSuffix(r.URL.Path, "/console"):
			<-r.Context().Done()
		}
	})
	var out bytes.Buffer
	if err := c.remote().Attach(t.Context(), console.Target{Name: "web"}, strings.NewReader("ls\n\x14ignored"), &out); err != nil {
		t.Fatal(err)
	}
	if got := <-typed; got != "ls\n" {
		t.Fatalf("typed %q", got)
	}
}

func TestVolumes(t *testing.T) {
	want := make([]byte, 1<<20+77)
	copy(want[600<<10:], "data")
	var stored []byte
	cut := 0
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" {
			stored, _ = io.ReadAll(r.Body)
			return
		}
		w.Header().Set("Volume-Size", strconv.Itoa(len(want)))
		w.Write(stored[:len(stored)-cut])
	})
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in"), filepath.Join(dir, "out")
	if err := os.WriteFile(in, want, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.importVolume("v", in); err != nil {
		t.Fatal(err)
	}
	if err := c.exportVolume("v", out); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); !bytes.Equal(got, want) {
		t.Fatal("the copy differs")
	}
	if c.exportVolume("v", out) == nil {
		t.Error("replaced a file")
	}
	for _, cut = range []int{1, 8, len(stored) / 2} { // in the checksum, before it, in the data
		if c.exportVolume("v", out+"2") == nil {
			t.Errorf("accepted an export without its last %d bytes", cut)
		}
		if _, err := os.Stat(out + "2"); err == nil {
			t.Error("kept an incomplete file")
		}
	}
}

// The shell runs lines on the server, and lends the keyboard to a guest.
func TestShell(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch line := string(b); {
		case r.URL.Path == "/v1/guests":
			io.WriteString(w, `[{"id":3,"name":"mola"},{"id":4,"name":"mola"}]`)
		case strings.HasSuffix(r.URL.Path, "/console"):
			if r.URL.Query().Get("id") != "4" {
				t.Error("the console of another guest: ", r.URL)
			}
			if r.Method == "GET" {
				<-r.Context().Done()
			} else if line != "uname\n" {
				t.Errorf("the guest got %q", line)
			}
		case line == "start mola":
			io.WriteString(w, "Started process 4.\n")
		case line == "bad":
			http.Error(w, "refused", http.StatusBadRequest)
		default:
			io.WriteString(w, "ran "+line+"\n")
		}
	})
	const input = "ls\nbad\nmola\nuname\n\x14df\nattach 9\nexit\nrm all\n"
	const want = "ran ls\nrefused\nStarted process 4.\nCtrl-T returns to this shell.\n\nDetached from process 4.\nran df\nno such process, try ps\n"
	var out bytes.Buffer
	if err := c.remote().Shell(t.Context(), strings.NewReader(input), &out, false); err != nil || out.String() != want {
		t.Fatalf("%v, %q", err, out.String())
	}
	out.Reset()
	if err := c.remote().Shell(t.Context(), strings.NewReader("lx\bs\r\x1b[A\r\x04rm all\r"), &out, true); err != nil ||
		out.String() != "capybara:/> lx\b \bs\r\nran ls\r\ncapybara:/> ls\r\nran ls\r\ncapybara:/> " {
		t.Fatalf("%v, %q", err, out.String())
	}
}

func TestDisks(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/machine" || r.Header.Get("Cache-Control") != "no-cache" {
			t.Error(r.URL, r.Header.Get("Cache-Control"))
		}
		io.WriteString(w, `{"drives":[
			{"name":"card","mount":"/","uuid":"root-id"},
			{"name":"usb","bytes":1073741824,"mount":"/mnt/archive","uuid":"id","device_path":"/dev/disk/by-path/usb-2-4.3","duplicate_uuid":true},
			{"name":"usb2","mount_conflict":"/mnt/logs","uuid":"other"}
		]}`)
	})
	var b bytes.Buffer
	if err := c.disks(&b); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"  /  ", "1024 MiB", "/mnt/archive", "id (duplicate)", "/dev/disk/by-path/usb-2-4.3", "/mnt/logs (duplicate)"} {
		if !strings.Contains(b.String(), want) {
			t.Error(want, b.String())
		}
	}
}

func TestTimmyCommand(t *testing.T) {
	got := timmyCommand([]string{"timmy", "compose", "exec", "db", "sh", "-c", "echo 'quoted words'", ""})
	if got != `timmy compose exec db sh -c 'echo '\''quoted words'\''' ''` {
		t.Fatal(got)
	}
}
