//go:build integration

package test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// A server of a cloud lets in who has the keys that it was made with, without
// a password. The service is where Hetzner has it, and QEMU leads to it.
func TestCloud(t *testing.T) {
	flags := os.Getenv("QEMUFLAGS")
	if os.Getenv("NETWORK") != "on" || !strings.Contains(flags, "if=pflash") {
		t.Skip("run make test-pc or test-server")
	}
	nc, err := exec.LookPath("nc")
	if err != nil {
		t.Skip("needs nc")
	}
	signer := func() ssh.Signer {
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		s, err := ssh.NewSignerFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	first, second, stranger := signer(), signer(), signer()
	var id, name string
	var keys ssh.Signer
	var asked atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		switch r.Host + r.URL.Path {
		case "169.254.169.254/hetzner/v1/metadata/instance-id":
			fmt.Fprint(w, id)
		case "169.254.169.254/hetzner/v1/metadata/hostname":
			fmt.Fprint(w, name)
		case "169.254.169.254/hetzner/v1/metadata/public-keys":
			json.NewEncoder(w).Encode([]string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(keys.PublicKey()))) + " me@laptop\n"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer service.Close()
	_, servicePort, _ := net.SplitHostPort(service.Listener.Addr().String())
	port := freePort(t)
	netdev := regexp.MustCompile(`-netdev user,id=net0,\S+`)
	start := func(vendor, serial, path string) *machine {
		t.Helper()
		t.Setenv("QEMUFLAGS", netdev.ReplaceAllString(flags, "")+
			fmt.Sprintf(" -smbios type=1,manufacturer=%s,product=vServer,serial=%s", vendor, serial))
		return boot(t, append(diskArgs(path), "-netdev", fmt.Sprintf(
			"user,id=net0,net=169.254.0.0/16,host=169.254.0.2,dns=169.254.0.3,dhcpstart=169.254.0.15,ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22,guestfwd=tcp:169.254.169.254:80-cmd:%s 127.0.0.1 %s", port, nc, servicePort))...)
	}
	login := func(key ssh.Signer, wait time.Duration) (string, string, error) {
		var host string
		config := &ssh.ClientConfig{User: "root", Auth: []ssh.AuthMethod{ssh.PublicKeys(key)}, Timeout: 5 * time.Second,
			HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error { host = ssh.FingerprintSHA256(k); return nil }}
		for deadline := time.Now().Add(wait); ; time.Sleep(500 * time.Millisecond) {
			host = ""
			c, err := ssh.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port), config)
			if err == nil {
				defer c.Close()
				s, err := c.NewSession()
				if err != nil {
					return host, "", err
				}
				out, err := s.CombinedOutput("machine --json")
				return host, string(out), err
			}
			if host != "" || time.Now().After(deadline) {
				return host, "", err
			}
		}
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path)

	// Nobody types anything at the console.
	id, name, keys = "42", "web-1.example.com", first
	m := start("Hetzner", "42", path)
	print, _, err := login(first, 90*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := login(stranger, 5*time.Second); err == nil {
		t.Fatal("a stranger has access")
	}
	// With a key, nobody has to choose a password.
	if got := m.until(prompt); strings.Contains(got, question) {
		t.Fatal(got)
	}
	m.expect("cat etc/hostname", "web-1\n")
	m.expect("cat etc/cloud.id", "42\n")
	waitCommand(t, m, "logs", `Cloud setup: Hetzner: server 42, name "web-1", 1 SSH keys`)
	if asked.Load() != 3 {
		t.Fatal(asked.Load(), "requests")
	}

	// It is set up, and does not ask again, neither the cloud nor for a password.
	keys = second
	m.send("reboot")
	if got := m.until(prompt); strings.Contains(got, "assword") {
		t.Fatal(got)
	}
	if again, _, err := login(first, 60*time.Second); err != nil || again != print {
		t.Fatal(again, err)
	}
	if asked.Load() != 3 {
		t.Fatal("asked again")
	}
	m.stop()

	// A copy of the disk in another server has a host key of its own.
	id, name = "43", "web-2"
	m = start("Hetzner", "43", path)
	m.until(prompt)
	copied, _, err := login(second, 90*time.Second)
	if err != nil || copied == print {
		t.Fatal(copied, err)
	}
	m.expect("cat etc/hostname", "web-2\n")
	m.stop()

	// An answer for another server changes nothing.
	fresh := filepath.Join(t.TempDir(), "fresh.img")
	image(t, "create", fresh)
	count := asked.Load()
	m = start("Hetzner", "44", fresh)
	m.until("Press Enter to go on without them.\n")
	for asked.Load() == count {
		time.Sleep(100 * time.Millisecond)
	}
	m.send("") // does not wait for a minute, and is no answer to the question
	if got := m.until(prompt); !strings.Contains(got, question) {
		t.Fatal(got)
	}
	m.expect("cat .ssh/authorized_keys", "error: file not found\n")
	m.stop()

	// Neither does another vendor's machine ask.
	count = asked.Load()
	m = start("QEMU", "43", fresh)
	m.until(prompt)
	time.Sleep(5 * time.Second)
	if asked.Load() != count {
		t.Fatal("asked in an unknown network")
	}
	m.expect("cat etc/cloud.id", "error: file not found\n")
	m.stop()

	// A machine that has a password keeps its access as it is.
	m = start("QEMU", "43", fresh)
	m.until(prompt)
	m.choose(secret)
	m.stop()
	m = start("Hetzner", "43", fresh)
	m.until(prompt)
	waitCommand(t, m, "cat etc/cloud.id", "43\n")
	m.expect("cat .ssh/authorized_keys", "error: file not found\n")
	if asked.Load() != count {
		t.Fatal("asked for a machine in use")
	}
	m.stop()
}
