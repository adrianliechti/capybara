//go:build integration

package test

import (
	"bytes"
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
	"strconv"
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
	// The tool can be loaded directly, embedded in the Pi kernel or
	// bundled with the PC's EFI loader. Keep every offset and size intact.
	re := regexp.MustCompile(`(?:file=(?:fat:)?|-kernel )([^, ]+/(?:nettool\.elf|kernel8\.img|efi-default))(?:,| |$)`)
	match := re.FindStringSubmatch(flags)
	if match == nil {
		t.Fatalf("cannot find the test boot image in %s", flags)
	}
	src := match[1]
	if !filepath.IsAbs(src) {
		src = filepath.Join("..", src)
	}
	dest := filepath.Join(t.TempDir(), filepath.Base(src))
	t.Setenv("QEMUFLAGS", strings.Replace(flags, match[1], dest, 1))
	if filepath.Base(src) == "efi-default" {
		name := map[string]string{"arm64": "BOOTAA64.EFI", "amd64": "BOOTX64.EFI"}[os.Getenv("TEST_ARCH")]
		src = filepath.Join(src, "EFI/BOOT", name)
		dest = filepath.Join(dest, "EFI/BOOT", name)
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			t.Fatal(err)
		}
	}
	image, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	tag := regexp.MustCompile(`CABUNDLE[0-9]{8}`).FindAllIndex(image, -1)
	if len(tag) != 1 {
		t.Fatalf("%s has %d certificate bundles", src, len(tag))
	}
	at := tag[0][0]
	n, err := strconv.Atoi(string(image[at+8 : at+16]))
	root := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})
	if err != nil || n < len(root) || n > at || !bytes.HasPrefix(image[at-n:], []byte("-----BEGIN CERTIFICATE-----")) {
		t.Fatal("invalid certificate bundle")
	}
	copy(image[at-len(root):], root)
	copy(image[at:], fmt.Sprintf("CABUNDLE%08d", len(root)))
	if err = os.WriteFile(dest, image, 0600); err != nil {
		t.Fatal(err)
	}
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
	private.Config.ErrorLog = log.New(io.Discard, "", 0)
	private.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	private.StartTLS()
	server := strings.TrimPrefix(guestURL(private), "https://")
	path := filepath.Join(t.TempDir(), "disk.img")
	defaultDisk(t, path)
	trustRegistry(t, der)
	putFile(t, path, "compose.yaml", "services:\n  reader:\n    image: "+server+"/box\n    command: [cat, /etc/motd]\n    mem_limit: 128m\n")
	sshPort := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22", sshPort), 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	at := m.guestShell()
	login := func(cmd, secret, want string) {
		t.Helper()
		m.send(cmd + " " + server)
		if strings.Contains(cmd, "--password-stdin") {
			if m.bootedZsh {
				m.until("Ctrl-T to detach.\n")
			} else {
				m.until("Ctrl-] to stop.\n")
			}
		} else {
			m.until("Password or access token: ")
		}
		m.send(secret)
		got := m.until(at)
		if strings.Contains(got, secret) || !strings.Contains(got, want) {
			t.Fatalf("login returned %q", strings.ReplaceAll(got, secret, "<redacted>"))
		}
	}
	t.Log("checking private pulls, rejected credentials and logout")
	login("timmy compose login -u capy", token, "Login succeeded")
	login("timmy login -u capy", "wrong-credential", "401")
	m.ask(at, "timmy compose up", "reader | second")
	m.ask(at, "timmy run "+server+"/box cat /etc/motd", "\nsecond\n")
	m.ask(at, "timmy compose logout "+server, "Logged out")
	m.send("timmy compose up")
	m.guestStatus(1)
	login("timmy registry login --password-stdin -u capy", token, "Login succeeded")
	m.ask(at, "timmy compose up", "reader | second")
	m.ask(at, "timmy logout "+server, "Logged out")
	m.leaveGuestShell()
	// Exercise the same private registry via SSH. The input may be a
	// token with no trailing newline. It must not reach stdout or logs.
	t.Log("signing in over SSH using --password-stdin")
	remote := newHost(t, sshPort)
	remote.login(findPrint(m.choose(secret)))
	out, err := remote.command("timmy compose login -u capy --password-stdin "+server, token)
	if err != nil || strings.Contains(out, token) || !strings.Contains(out, "Login succeeded") {
		t.Fatalf("SSH login: %v %q", err, strings.ReplaceAll(out, token, "<redacted>"))
	}
	// Both the login process and the entire SSH service can exit. A new
	// launcher at the physical console still has the host's login.
	remote.disconnect()
	m.send("ssh off")
	// The local screen can also have an earlier notification about
	// the exit of the remote login process.
	m.until("ssh off\nSSH and SFTP are off. Start them with ssh on.\n" + prompt)
	m.ask(m.guestShell(), "timmy run "+server+"/box cat /etc/motd", "\nsecond\n")
	m.leaveGuestShell()
	t.Log("the local console pulled a private image with sshd stopped")
	m.send("ssh on")
	m.until(prompt)
	remote.login(m.print())
	if got, err := remote.command("timmy compose up", ""); err != nil || !strings.Contains(got, "reader | second") || strings.Contains(got, token) {
		t.Fatalf("SSH compose up: %v %q", err, strings.ReplaceAll(got, token, "<redacted>"))
	}
	if got, err := remote.command("timmy registry logout "+server, ""); err != nil || !strings.Contains(got, "Logged out") {
		t.Fatalf("logout: %v %q", err, got)
	}
	// A token service challenges the client again for a repository
	// scope when pulling. A reboot must forget the verified credential.
	t.Log("checking bearer token scope and reboot")
	bearer.Store(true)
	at = m.guestShell()
	login("timmy compose login -u capy --password-stdin", token, "Login succeeded")
	m.ask(at, "timmy compose up", "reader | second")
	if !scoped.Load() {
		t.Fatal("no pull-scoped registry token requested")
	}
	m.leaveGuestShell()
	m.stop()
	m = boot(t, diskArgs(path)...)
	m.until(prompt)
	m.guestShell()
	m.send("timmy compose up")
	m.guestStatus(1)
	m.leaveGuestShell()
	m.stop()
}
