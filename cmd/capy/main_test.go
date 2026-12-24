package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func server(t *testing.T, h http.HandlerFunc) (*httptest.Server, string) {
	s := httptest.NewUnstartedServer(h)
	s.Config.ErrorLog = nil
	s.StartTLS()
	t.Cleanup(s.Close)
	pin := sha256.Sum256(s.Certificate().RawSubjectPublicKeyInfo)
	return s, s.URL + "#secret." + hex.EncodeToString(pin[:])
}

func TestPinnedServer(t *testing.T) {
	requests := 0
	_, address := server(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("no token")
		}
		io.WriteString(w, "hello")
	})
	c, err := dial(address)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.text("GET", "/", ""); err != nil || got != "hello" {
		t.Fatal(got, err)
	}
	// Another key must not even see the token.
	c, err = dial(address[:len(address)-2] + "00")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.text("GET", "/", ""); err == nil || !strings.Contains(err.Error(), "another key") || requests != 1 {
		t.Fatal(requests, err)
	}
	for _, bad := range []string{"", "https://host", "http" + address[5:], "https://host#token", "https://host#token.12", "https://host#." + strings.Repeat("0", 64)} {
		if _, err := dial(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestConsole(t *testing.T) {
	typed := make(chan string, 1)
	_, address := server(t, func(w http.ResponseWriter, r *http.Request) {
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
	c, err := dial(address)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := c.guestConsole("web", 0, newKeyboard(strings.NewReader("ls\n\x14ignored")), &out); err != nil {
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
	_, address := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" {
			stored, _ = io.ReadAll(r.Body)
			return
		}
		w.Header().Set("Volume-Size", strconv.Itoa(len(want)))
		w.Write(stored[:len(stored)-cut])
	})
	c, err := dial(address)
	if err != nil {
		t.Fatal(err)
	}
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
	_, address := server(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch line := string(b); {
		case r.URL.Path == "/v1/guests":
			io.WriteString(w, `[{"id":3,"name":"roomette"},{"id":4,"name":"roomette"}]`)
		case strings.HasSuffix(r.URL.Path, "/console"):
			if r.URL.Query().Get("id") != "4" {
				t.Error("the console of another guest: ", r.URL)
			}
			if r.Method == "GET" {
				<-r.Context().Done()
			} else if line != "uname\n" {
				t.Errorf("the guest got %q", line)
			}
		case line == "start roomette":
			io.WriteString(w, "Started process 4.\n")
		case line == "bad":
			http.Error(w, "refused", http.StatusBadRequest)
		default:
			io.WriteString(w, "ran "+line+"\n")
		}
	})
	c, err := dial(address)
	if err != nil {
		t.Fatal(err)
	}
	const input = "ls\nbad\nroomette\nuname\n\x14df\nattach 9\nexit\nrm all\n"
	const want = "ran ls\nrefused\nStarted process 4.\nCtrl-T returns to this shell.\n\nDetached from process 4.\nran df\nno such process, try ps\n"
	var out bytes.Buffer
	if err := c.shell(newKeyboard(strings.NewReader(input)), &out, false); err != nil || out.String() != want {
		t.Fatalf("%v, %q", err, out.String())
	}
	out.Reset()
	if err := c.shell(newKeyboard(strings.NewReader("lx\bs\r\x1b[A\r\x04rm all\r")), &out, true); err != nil ||
		out.String() != "capybara> lx\b \bs\r\nran ls\r\ncapybara> ls\r\nran ls\r\ncapybara> " {
		t.Fatalf("%v, %q", err, out.String())
	}
}
