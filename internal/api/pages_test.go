package api

import (
	"bytes"
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestPages(t *testing.T) {
	s := start(t, newFake())
	if _, ok := pages()["/"]; !ok {
		t.Fatal(`there are no pages, type "make web" first`)
	}
	for path, p := range pages() {
		want := p.data
		if p.packed {
			z, err := gzip.NewReader(bytes.NewReader(p.data))
			if err != nil {
				t.Fatal(path, err)
			}
			want, _ = io.ReadAll(z)
		}
		// The first client unpacks by itself, the second one cannot.
		for _, header := range [][]string{nil, {"Accept-Encoding", "identity"}} {
			resp := s.request("", "GET", path, "", header...)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 || p.kind == "" || resp.Header.Get("Content-Type") != p.kind || !bytes.Equal(body, want) {
				t.Error(path, header, resp.Status, resp.Header)
			}
		}
		resp := s.request("", "GET", path, "", "Accept-Encoding", "gzip")
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		h := resp.Header
		if !bytes.Equal(body, p.data) || (h.Get("Content-Encoding") == "gzip") != p.packed {
			t.Error(path, "comes unpacked", h)
		}
		policy := h.Get("Content-Security-Policy")
		if !strings.HasPrefix(policy, "default-src 'none'; script-src 'self'; ") || !strings.Contains(policy, "frame-ancestors 'none'") ||
			strings.Contains(policy, "unsafe") || h.Get("X-Frame-Options") != "DENY" || h.Get("X-Content-Type-Options") != "nosniff" ||
			h.Get("Access-Control-Allow-Origin") != "" {
			t.Error(path, "is not protected:", h)
		}
		if code, body := s.as("", "GET", path, "", "If-None-Match", h.Get("ETag")); code != 304 || body != "" {
			t.Error(path, "comes twice", code)
		}
		// Nothing from elsewhere, and nothing that the policy would stop.
		text := string(want)
		if strings.HasSuffix(path, ".js") {
			continue
		}
		if regexp.MustCompile(`(src|href)="?(https?:|data:)|@import|<script>|<style`).MatchString(text) || strings.HasSuffix(path, ".css") && strings.Contains(text, "url(") {
			t.Error(path, "loads something")
		}
	}
	resp := s.request(s.session, "GET", "/v1/guests", "")
	resp.Body.Close()
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Error("answers stay in the browser:", resp.Header)
	}
}

// TestSources looks for ways in which a text from a guest could become HTML, and
// for places that outlive the session. The libraries have some of these words
// too, so this is about the pages alone, and the policy is about all of it.
func TestSources(t *testing.T) {
	files, _ := filepath.Glob("../../web/src/*.ts*")
	if len(files) < 10 {
		t.Fatal(files)
	}
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"http://", "https://", "innerHTML", "InnerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "javascript:", "document.cookie", "localStorage"} {
			if strings.Contains(string(b), bad) && !(bad == "localStorage" && filepath.Base(name) == "prefs.ts") {
				t.Errorf("%s has %q", name, bad)
			}
		}
	}
}

// TestScripts runs the tests of the pages, which are in TypeScript.
func TestScripts(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node to run TypeScript")
	}
	tests, _ := filepath.Glob("../../web/tests/*.test.ts")
	if len(tests) == 0 {
		t.Fatal("no tests")
	}
	if out, err := exec.Command(node, append([]string{"--test"}, tests...)...).CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

// TestDemo shows the pages with invented guests, for work on them:
// WEB_DEMO=127.0.0.1:9443 go test -run TestDemo -timeout 0 ./internal/api
func TestDemo(t *testing.T) {
	at := os.Getenv("WEB_DEMO")
	if at == "" {
		t.Skip("for a browser only")
	}
	f := newFake()
	f.files["web.vm"] = "image=mola disk=web memory=512 forward=8080:80 autostart=on restart=on"
	f.files["database.vm"] = "image=mola disk=database memory=1024 cpus=2 network=own"
	f.files["test.vm"] = "image=mola disk=test"
	f.files["crash.log"] = "=== The kernel crashed on 2026-12-20 10:11:12 UTC, 300 s after its start. The console before:\nKernel panic: test\n"
	f.volumes = []*fakeVolume{{"mola", true, make([]byte, 58<<20), ""}, {"web", false, make([]byte, 64<<20), "web"}, {"test", false, make([]byte, 48<<20), ""}, {"database", false, make([]byte, 32<<20), "database"}}
	f.running["web"], f.running["database"] = 2, 3
	f.logs["web"] = "Debian GNU/Linux 13\r\nmola# "
	f.logs["test"] = "the end\r\n"
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	cert, err := Certificate(key, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/guests/{name}/console", func(w http.ResponseWriter, r *http.Request) {
		from, _ := strconv.Atoi(r.URL.Query().Get("from"))
		for range 150 {
			f.mu.Lock()
			text := f.logs[r.PathValue("name")]
			f.mu.Unlock()
			if len(text) > from {
				w.Header().Set("Next", strconv.Itoa(len(text)))
				io.WriteString(w, text[from:])
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		w.Header().Set("Next", strconv.Itoa(from))
	})
	mux.HandleFunc("POST /v1/guests/{name}/console", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.logs[r.PathValue("name")] += strings.ReplaceAll(string(b), "\r", "\r\nmola# ")
	})
	mux.HandleFunc("POST /v1/guests/{name}/start", func(w http.ResponseWriter, r *http.Request) { f.run("start " + r.PathValue("name")) })
	mux.HandleFunc("POST /v1/guests/{name}/stop", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.running, r.PathValue("name"))
	})
	server := &http.Server{Addr: at, Handler: New(f.system()).Handler(right, mux), TLSConfig: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: key}}}}
	fmt.Println("https://"+at, "with the password", secret)
	if err := server.ListenAndServeTLS("", ""); !errors.Is(err, http.ErrServerClosed) {
		t.Fatal(err)
	}
}
