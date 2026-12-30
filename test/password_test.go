//go:build integration

package test

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/password"
	"golang.org/x/crypto/ssh"
)

const (
	secret  = "correct horse battery"
	another = "The same once more: "
)

// choose sets the password of the machine on its console.
func (m *machine) choose(text string) string {
	m.t.Helper()
	m.send("password")
	out := m.until(": ")
	m.send(text)
	out += m.until(another)
	m.send(text)
	return out + m.until(prompt)
}

// print returns the SSH host key fingerprint, once the service has it.
func (m *machine) print() string {
	m.t.Helper()
	for range 120 {
		m.send("ssh")
		if print := findPrint(m.until(prompt)); print != "" {
			return print
		}
		time.Sleep(250 * time.Millisecond)
	}
	m.t.Fatal("the service did not start")
	return ""
}

func findPrint(out string) string {
	if !strings.Contains(out, "ssh root@") {
		return ""
	}
	return regexp.MustCompile("SHA256:[A-Za-z0-9+/]{43}").FindString(out)
}

// A machine with the network utility and a new disk asks for a password
// before anything else, and at each start until it has one.
func TestFirstStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path)
	if os.Getenv("NETWORK") == "off" {
		// The offline image omits the utility that asks the question.
		m := boot(t, diskArgs(path)...)
		if out := m.until(prompt); strings.Contains(out, question) {
			t.Fatal(out)
		}
		m.stop()
		return
	}
	t.Setenv("TEST_ASKS", "1")
	m := boot(t, diskArgs(path)...)
	if got := m.until(question); !strings.Contains(got, "Welcome to Capybara OS. This machine has no password yet.") || strings.Contains(got, "Type help") {
		t.Fatal(got)
	}
	// Neither of the keys that leave a guest ends more than the question.
	m.key(29)
	m.key(detachKey)
	if got := m.until(prompt); !strings.Contains(got, "\nWithout a password, only this console manages the machine.") || strings.Contains(got, "Type help for commands.") {
		t.Fatal(got)
	}
	m.expect("ssh on", "The machine has no password yet. Choose one with the command password.\n")
	m.expect("password "+secret, "usage: password, which asks for it\n")
	free := m.free()
	m.send("reboot")
	m.until(question)
	m.send("short")
	if got := m.until(question); !strings.Contains(got, "\nThat does not work: it needs 8 characters or more.\n") {
		t.Fatal(got)
	}
	m.send(secret)
	m.until(another)
	m.send(secret + ".")
	if got := m.until(question); !strings.Contains(got, "\nThese two are not the same.") {
		t.Fatal(got)
	}
	m.send(secret)
	m.until(another)
	m.send(secret)
	got := m.until(prompt)
	if !strings.Contains(got, "\nThe password is set.") || strings.Contains(got, "Type help for commands.") || strings.Contains(got, secret) {
		t.Fatal(got)
	}
	if online := os.Getenv("NETWORK") == "on"; online != (findPrint(got) != "") {
		t.Fatal(got)
	}
	record := func() string {
		t.Helper()
		m.send("cat etc/password")
		return strings.Split(m.until(prompt), "\n")[1]
	}
	if !password.Check(record(), secret) {
		t.Fatal("another password")
	}
	m.expect("ssh off", "SSH and SFTP are off. Start them with ssh on.\n")

	// Enter keeps the old one.
	m.send("password")
	m.until("New password, or Enter to keep the old one: ")
	m.send("")
	m.until(prompt)
	if !password.Check(record(), secret) {
		t.Fatal("the password changed")
	}
	if got := m.choose(secret + " two"); !strings.Contains(got, "The new password is set.") || !password.Check(record(), secret+" two") {
		t.Fatal(got)
	}
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.send("reboot")
	if got := m.until(prompt); strings.Contains(got, "assword") {
		t.Fatal("asks again:", got)
	}
	m.expect("keyboard ch", "The USB keyboard has the layout Swiss.\n")
	m.expect("keyboard fr", "usage: keyboard [us|uk|de|ch]\n")
	m.expect("cat etc/keyboard", "ch\n")
	m.stop()
}

// chooseByKeys sets a password with a keyboard whose layout nobody has chosen.
func chooseByKeys(m *machine, command qemuCommand) {
	m.t.Helper()
	m.expect("rm etc/keyboard", "") // where until answered the question
	m.asks = true
	defer func() { m.asks = false }()
	pressKeys(command, "p", "a", "s", "s", "w", "o", "r", "d", "ret")
	if got := m.until(which); !strings.Contains(got, "\nWhich keyboard is this?\n  1  US\n") {
		m.t.Fatal(got)
	}
	pressKeys(command, "3", "ret")
	if got := m.until(question); !strings.Contains(got, "The USB keyboard has the layout German.\n") {
		m.t.Fatal(got)
	}
	for _, end := range []string{another, prompt} {
		pressKeys(command, "z", "semicolon", "minus", "y", "1", "2", "3", "4", "ret")
		m.until(end)
	}
	m.send("cat etc/password")
	if got := m.until(prompt); !password.Check(strings.Split(got, "\n")[1], "yößz1234") {
		m.t.Fatal("another password than on the keys")
	}
	m.send("keyboard")
	if got := m.until(prompt); !strings.Contains(got, "The USB keyboard has the layout German.\n") || !strings.Contains(got, "  keyboard\n") {
		m.t.Fatal(got)
	}
}

// Sessions end with a new password, also those that programs have.
func TestNewPassword(t *testing.T) {
	if os.Getenv("NETWORK") != "on" {
		t.Skip("run make test-management")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path)
	port := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22", port), 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	print := findPrint(m.choose(secret))
	if print == "" {
		t.Fatal("no address after the choice of a password")
	}
	r := newHost(t, port)
	for _, c := range []struct{ password, print, want string }{
		{"wrong horse", print, "unable to authenticate"},
		{secret, "SHA256:wrong", "unexpected SSH host key"},
	} {
		if client, err := r.dial(c.print, c.password); err == nil {
			client.Close()
			t.Fatal("logged in with the wrong password or key")
		} else if !strings.Contains(err.Error(), c.want) {
			t.Fatal(err)
		}
	}
	r.login(print)
	if out, _ := r.command("password", ""); !strings.Contains(out, "unavailable on this console") {
		t.Fatal(out)
	}
	ended := make(chan error, 1)
	go func() { ended <- r.Wait() }()
	if got := m.choose(secret + " two"); !strings.Contains(got, "The new password is set.") {
		t.Fatal(got)
	}
	select {
	case <-ended:
	case <-time.After(8 * time.Second):
		t.Fatal("the old session is still connected")
	}
	if again := m.print(); again != print {
		t.Fatalf("the host key changed from %s to %s", print, again)
	}
	if client, err := r.dial(print, secret); err == nil {
		client.Close()
		t.Fatal("logged in with the old password")
	}
	client, err := r.dial(print, secret+" two")
	if err != nil {
		t.Fatal(err)
	}
	client.Close()
	m.expect("ssh off", "SSH and SFTP are off. Start them with ssh on.\n")
	m.choose(secret)
	m.expect("ssh", "SSH and SFTP are off. Start them with ssh on.\n")
	m.stop()
}

// A disk from before /etc keeps its password, SSH key and settings.
func TestSettingsMove(t *testing.T) {
	if os.Getenv("NETWORK") != "on" {
		t.Skip("run make test-management")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path)
	record, err := password.Record(secret)
	if err != nil {
		t.Fatal(err)
	}
	seed := bytes.Repeat([]byte{7}, ed25519.SeedSize)
	signer, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
	if err != nil {
		t.Fatal(err)
	}
	old := map[string]string{
		"password": record, "ssh.key": base64.StdEncoding.EncodeToString(seed), "ssh.mode": "on",
		"keyboard": "ch", "hostname": "shop",
	}
	for name, content := range old {
		file := filepath.Join(t.TempDir(), "setting")
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		image(t, "put", path, file, name)
	}
	port := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22", port), 1))
	m := boot(t, diskArgs(path)...)
	for range 2 { // the second start finds them in /etc
		if got := m.until(prompt); strings.Contains(got, question) || strings.Contains(got, "cannot move") {
			t.Fatal(got)
		}
		h := newHost(t, port)
		h.login(ssh.FingerprintSHA256(signer.PublicKey()))
		h.disconnect()
		m.send("ls /")
		root := m.until(prompt)
		for name := range old {
			if strings.Contains(root, name) {
				t.Fatal(name, " is still in ", root)
			}
		}
		m.expect("cat etc/hostname", "shop\n")
		m.expect("cat etc/ssh/mode", "on\n")
		m.expect("cat etc/keyboard", "ch\n")
		m.send("reboot")
	}
	m.until(prompt)
	m.stop()
}
