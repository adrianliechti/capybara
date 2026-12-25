//go:build integration

package test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A disposable test boot gets the registry's CA. The normal build and
// the guest launcher still use their own trust roots and verification.
func trustRegistry(t *testing.T, cert []byte) {
	t.Helper()
	flags := os.Getenv("QEMUFLAGS")
	loader := regexp.MustCompile(`file=([^, ]+/nettool\.elf),addr=0x41000000`)
	size := regexp.MustCompile(`addr=0x41fff008,data=[0-9]+,`)
	match := loader.FindStringSubmatch(flags)
	if match == nil || !size.MatchString(flags) {
		t.Skip("requires the direct QEMU kernel loader")
	}
	src := match[1]
	if !filepath.IsAbs(src) {
		src = filepath.Join("..", src)
	}
	image, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	root := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})
	image = append(image, root...)
	image = fmt.Appendf(image, "CABUNDLE%08d", len(root))
	file := filepath.Join(t.TempDir(), "manager.elf")
	if err = os.WriteFile(file, image, 0600); err != nil {
		t.Fatal(err)
	}
	flags = strings.Replace(flags, match[1], file, 1)
	t.Setenv("QEMUFLAGS", size.ReplaceAllString(flags, fmt.Sprintf("addr=0x41fff008,data=%d,", len(image))))
}

func TestTimmyLogin(t *testing.T) {
	hub := newRegistry(t)
	token, ticket := rand.Text(), rand.Text()
	var bearer, scoped atomic.Bool
	private := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pw, ok := r.BasicAuth()
		authorized := ok && user == "capy" && pw == token
		if bearer.Load() {
			if r.URL.Path == "/token" {
				if !authorized || r.URL.Query().Get("service") != "registry" {
					http.Error(w, "credentials required", http.StatusUnauthorized)
					return
				}
				if strings.Contains(r.URL.Query().Get("scope"), "repository:box:pull") {
					scoped.Store(true)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"token":"%s","expires_in":300}`, ticket)
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+ticket {
				w.Header().Set("WWW-Authenticate", `Bearer realm="https://`+r.Host+`/token",service="registry"`)
				http.Error(w, "token required", http.StatusUnauthorized)
				return
			}
		} else if !authorized {
			w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
			http.Error(w, "login required", http.StatusUnauthorized)
			return
		}
		hub.ServeHTTP(w, r)
	}))
	defer private.Close()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IPAddresses: []net.IP{net.ParseIP("10.0.2.2")}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	trustRegistry(t, der)
	private.Config.ErrorLog = log.New(io.Discard, "", 0)
	private.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	private.StartTLS()
	server := strings.TrimPrefix(guestURL(private), "https://")
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "256")
	putFile(t, path, "compose.yaml", "services:\n  reader:\n    image: "+server+"/box\n    command: [cat, /etc/motd]\n    mem_limit: 128m\n")
	api := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:8443", api), 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	login := func(cmd, secret, want string) {
		t.Helper()
		m.send(cmd + " " + server)
		if strings.Contains(cmd, "--password-stdin") {
			m.until("Ctrl-] to stop.\n")
		} else {
			m.until("Password or access token: ")
		}
		m.send(secret)
		got := m.until(prompt)
		if strings.Contains(got, secret) || !strings.Contains(got, want) {
			t.Fatalf("login returned %q", strings.ReplaceAll(got, secret, "<redacted>"))
		}
	}
	login("timmy compose login -u capy", token, "Login succeeded")
	login("timmy login -u capy", "wrong-credential", "401")
	m.ask(prompt, "timmy compose up", "reader | second")
	m.ask(prompt, "timmy run "+server+"/box cat /etc/motd", "\nsecond\n")
	m.ask(prompt, "timmy compose logout "+server, "Logged out")
	m.ask(prompt, "timmy compose up", "Roomette exited with status 1")
	login("timmy registry login --password-stdin -u capy", token, "Login succeeded")
	m.ask(prompt, "timmy compose up", "reader | second")
	m.ask(prompt, "timmy logout "+server, "Logged out")
	// Exercise the same private registry via capy. The input may be a
	// token with no trailing newline. It must not reach stdout or logs.
	remote := newRemote(t, api)
	remote.login(findPrint(m.choose(secret)))
	out, err := remote.try("", token, "timmy", "compose", "login", "-u", "capy", "--password-stdin", server)
	if err != nil || strings.Contains(out, token) || !strings.Contains(out, "Login succeeded") {
		t.Fatalf("capy login: %v %q", err, strings.ReplaceAll(out, token, "<redacted>"))
	}
	if got, err := remote.try("", "", "timmy", "compose", "up"); err != nil || !strings.Contains(got, "reader | second") || strings.Contains(got, token) {
		t.Fatalf("capy compose up: %v %q", err, strings.ReplaceAll(got, token, "<redacted>"))
	}
	if got, err := remote.try("", "", "timmy", "registry", "logout", server); err != nil || !strings.Contains(got, "Logged out") {
		t.Fatalf("logout: %v %q", err, got)
	}
	// A token service challenges the client again for a repository
	// scope when pulling. A reboot must forget the verified credential.
	bearer.Store(true)
	login("timmy compose login -u capy --password-stdin", token, "Login succeeded")
	m.ask(prompt, "timmy compose up", "reader | second")
	if !scoped.Load() {
		t.Fatal("no pull-scoped registry token requested")
	}
	m.stop()
	m = boot(t, diskArgs(path)...)
	m.until(prompt)
	m.ask(prompt, "timmy compose up", "Roomette exited with status 1")
	m.stop()
}
