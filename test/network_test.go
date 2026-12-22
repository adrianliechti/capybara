//go:build integration

package test

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/fs"
)

// QEMU's IPv4 user network routes the gateway address to host loopback.
// Nothing in this suite needs a public service, a token or a privileged port.
func guestURL(server *httptest.Server) string {
	return strings.Replace(server.URL, "127.0.0.1", "10.0.2.2", 1)
}

func checkGuestNetwork(t *testing.T, kind string, check func(string, string)) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "served by the host")
	}))
	defer server.Close()
	check("cat /etc/resolv.conf", "nameserver 192.168.127.1")
	if kind == "roomette" {
		check("ping -c 1 -W 3 10.0.2.2", "1 packets received")
		check("wget -qO- "+guestURL(server), "\nserved by the host\n")
	} else {
		check("curl -fsS --max-time 10 "+guestURL(server), "\nserved by the host\n")
	}
}

func testGateway(t *testing.T, check func(string, string)) {
	t.Helper()
	var authenticated atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Errorf("request: %v", err)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"object":"list","data":[{"id":"gpt-5.4","object":"model"}]}`)
		case "/v1/responses":
			if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer disposable-test" {
				http.Error(w, "missing test authorization", http.StatusUnauthorized)
				return
			}
			authenticated.Store(true)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, `data: {"type":"response.completed","sequence_number":1,"response":{"output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","phase":"final_answer","content":[{"type":"output_text","text":"local gateway replied","annotations":[]}]}],"usage":{"input_tokens":2,"output_tokens":3}}}

data: [DONE]

`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	check("export WINGMAN_URL="+guestURL(server)+" WINGMAN_TOKEN=disposable-test", "")
	check("WINGMAN_MODEL=gpt-5.4 WINGMAN_CALLER=e2e wingman exec hello", "local gateway replied")
	if !authenticated.Load() {
		t.Fatal("the local gateway received no authenticated request")
	}
}

// Exercise the real NIC, QEMU NAT, user-mode Go client and WFS1 commit. The
// response crosses multiple TCP windows and contains non-text bytes.
func TestNetwork(t *testing.T) {
	path := filepath.Join(t.TempDir(), "download.img")
	image(t, "create", path)
	m := withDisk(t, path)
	if os.Getenv("NETWORK") == "off" {
		m.expect("net", "network offline\n")
		m.expect("wget http://10.0.2.2/", "network offline\n")
		m.stop()
		return
	}
	m.send("net")
	if out := m.until(prompt); !strings.Contains(out, "10.0.2.15/24  gateway 10.0.2.2  DNS 10.0.2.3") {
		t.Fatalf("bad network config: %q", out)
	}
	m.send("ping 10.0.2.2")
	if out := m.until(prompt); !strings.Contains(out, "32 bytes from 10.0.2.2 in ") {
		t.Fatalf("gateway ping: %q", out)
	}

	content := make([]byte, fs.MaxSize)
	for i := range content {
		content[i] = byte(i*193 + i/251)
	}
	holding := make(chan struct{})
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/small", http.StatusFound)
		case "/small":
			fmt.Fprint(w, "hello over TCP\n")
		case "/full":
			w.Write(content)
		case "/overflow":
			w.Write(content)
			w.Write([]byte{0})
		case "/short":
			w.Header().Set("Content-Length", "80")
			io.WriteString(w, "an incomplete response")
		case "/hold":
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			close(holding)
			select {
			case <-r.Context().Done():
			case <-release:
			}
		default:
			http.Error(w, "no such download", http.StatusNotFound)
		}
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	defer close(release)
	wget := "wget " + guestURL(server)
	m.expect(wget+"/redirect", "hello over TCP\n")
	m.expect(wget+"/full binary", fmt.Sprintf("saved %d bytes\n", len(content)))
	m.expect("write note original", "")
	for _, tc := range []struct{ path, err string }{
		{"/overflow", "response exceeds 65536 bytes"},
		{"/short", "unexpected EOF"},
		{"/missing", "HTTP 404"},
	} {
		m.send(wget + tc.path + " note")
		if got := m.until(prompt); !strings.Contains(got, tc.err) {
			t.Errorf("%s: got %q, want %q", tc.path, got, tc.err)
		}
		m.expect("cat note", "original\n")
	}
	// QEMU maps the host to 10.0.2.2. The test server presents an
	// untrusted certificate. The client must fail without replacing note.
	tlsServer := httptest.NewUnstartedServer(handler)
	tlsServer.Config.ErrorLog = log.New(io.Discard, "", 0)
	tlsServer.StartTLS()
	defer tlsServer.Close()
	m.send("wget " + guestURL(tlsServer) + "/small note")
	if out := m.until(prompt); !strings.Contains(out, "failed to verify certificate") {
		t.Fatalf("untrusted server: %q", out)
	}
	m.expect("cat note", "original\n")
	m.send(wget + "/hold note")
	select {
	case <-holding:
	case <-time.After(10 * time.Second):
		t.Fatal("download did not start")
	}
	if _, err := m.in.Write([]byte{3}); err != nil {
		t.Fatal(err)
	}
	if got := m.until(prompt); !strings.Contains(got, "^C") {
		t.Fatalf("cancellation: %q", got)
	}
	m.send(wget + "/small")
	m.send("cat note")
	if got := m.until(prompt); !strings.Contains(got, "hello over TCP\n") {
		t.Fatalf("client could not restart: %q", got)
	}
	if got := m.until(prompt); got != "cat note\noriginal\n"+prompt {
		t.Fatalf("typeahead after cancellation: %q", got)
	}
	m.stop()
	if got := image(t, "cat", path, "binary"); got != string(content) {
		t.Fatalf("downloaded data mismatch, got %d bytes", len(got))
	}
}
