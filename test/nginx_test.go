//go:build integration

package test

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise an actual registry image through the published port. The
// container sees a read-only bind while the managing computer edits it.
func TestComposeNginx(t *testing.T) {
	ref := os.Getenv("TEST_NGINX")
	if ref == "" {
		t.Skip("run make test-nginx")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "disk.img")
	defaultDisk(t, path)
	putFile(t, path, ".env", "WEB_IMAGE="+ref+"\n")
	putFile(t, path, "compose.yaml", `services:
  web:
    image: "${WEB_IMAGE}"
    ports: ["8080:80"]
    volumes:
      - ./site:/usr/share/nginx/html:ro
`)
	web, api := freePort(t), freePort(t)
	forwards := fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:8080,hostfwd=tcp:127.0.0.1:%d-:8443", web, api)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", forwards, 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	r := newRemote(t, api)
	r.login(findPrint(m.choose(secret)))
	m.expect("mkdir site", "")
	put := func(text string) {
		t.Helper()
		source := filepath.Join(dir, "index.html")
		if err := os.WriteFile(source, []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
		if out, err := r.try("", "", "put", source, "site/index.html"); err != nil {
			t.Fatalf("capy put: %s %v", out, err)
		}
	}
	client := http.Client{Timeout: 4 * time.Second}
	defer client.CloseIdleConnections()
	page := func(want string, timeout time.Duration) {
		t.Helper()
		var last string
		for end := time.Now().Add(timeout); ; {
			resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/", web))
			if err == nil {
				b, readErr := io.ReadAll(io.LimitReader(resp.Body, 2048))
				resp.Body.Close()
				if readErr == nil && resp.StatusCode == 200 && string(b) == want {
					t.Logf("%s served %q", ref, want)
					return
				}
				last = fmt.Sprintf("%s %q %v", resp.Status, b, readErr)
			} else {
				last = err.Error()
			}
			out, err := r.try("", "", "timmy", "compose", "ps")
			if err != nil || !strings.Contains(out, "compose-default") || time.Now().After(end) {
				log, _ := r.try("", "", "timmy", "compose", "logs")
				t.Fatalf("waiting for %q, last HTTP result %s\nps: %s %v\n%s", want, last, out, err, log)
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
	put("one")
	m.ask(prompt, "timmy compose up -d", "Detached process")
	page("one", 8*time.Minute)
	m.ask(prompt, "timmy compose exec -T web nginx -t", "test is successful")
	put("updated from capy")
	page("updated from capy", 20*time.Second)
	m.expect("timmy compose down", "Stopping compose-default.\n")
	m.until("Roomette exited with status 0")
	m.until(prompt)
	m.expect("timmy compose ps", "Project is not running.\n")
	m.stop()
}
