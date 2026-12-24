package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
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
