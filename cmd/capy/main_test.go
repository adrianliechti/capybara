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
	if err := c.console("web", strings.NewReader("ls\n\x14ignored"), &out); err != nil {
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
