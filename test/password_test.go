//go:build integration

package test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/password"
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

// print returns the fingerprint of the certificate, once the service has it.
func (m *machine) print() string {
	m.t.Helper()
	for range 120 {
		m.send("api")
		if print := findPrint(m.until(prompt)); print != "" {
			return print
		}
		time.Sleep(250 * time.Millisecond)
	}
	m.t.Fatal("the service did not start")
	return ""
}

func findPrint(out string) string {
	lines := regexp.MustCompile(`(?m)^((?:[0-9A-F]{2}:?){16})$`).FindAllStringSubmatch(out, -1)
	if len(lines) != 2 || !regexp.MustCompile(`https://10\.0\.2\.\d+:8443\n.*capy login 10\.0\.2\.\d+\n`).MatchString(out) {
		return ""
	}
	return lines[0][1] + lines[1][1]
}

// remote is another computer that has capy.
type remote struct {
	t       *testing.T
	capy    string
	home    string
	address string
}

func newRemote(t *testing.T, port int) *remote {
	t.Helper()
	dir := t.TempDir()
	r := &remote{t, filepath.Join(dir, "capy"), filepath.Join(dir, "home"), fmt.Sprintf("127.0.0.1:%d", port)}
	if out, err := exec.Command("go", "build", "-o", r.capy, "../cmd/capy").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return r
}

// command runs capy, which gets the password if it is not empty.
func (r *remote) command(cmd *exec.Cmd, password string) *exec.Cmd {
	cmd.Env = append(os.Environ(), "HOME="+r.home, "XDG_CONFIG_HOME="+r.home, "CAPYBARA=", "CAPYBARA_PASSWORD="+password)
	return cmd
}

func (r *remote) try(password, stdin string, args ...string) (string, error) {
	cmd := r.command(exec.CommandContext(r.t.Context(), r.capy, args...), password)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return strings.ReplaceAll(string(out), "\r", ""), err
}

// login waits for the service, which can still be binding its port.
func (r *remote) login(print string) {
	r.t.Helper()
	for i := 0; ; i++ {
		out, err := r.try(secret, "", "login", r.address, print)
		if err == nil {
			return
		}
		if i == 240 || !strings.Contains(out, "refused") && !strings.Contains(out, "reset") && !strings.Contains(out, "EOF") {
			r.t.Fatalf("capy login: %v, %s", err, out)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// A machine with a new disk asks for a password before anything else, and at
// each start until it has one.
func TestFirstStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path)
	t.Setenv("TEST_ASKS", "1")
	m := boot(t, diskArgs(path)...)
	if got := m.until(question); !strings.Contains(got, "Welcome to Capybara OS. This machine has no password yet.") || strings.Contains(got, "Type help") {
		t.Fatal(got)
	}
	// Neither of the keys that leave a guest ends more than the question.
	m.key(29)
	m.key(detachKey)
	if got := m.until(prompt); !strings.Contains(got, "\nWithout a password, only this console manages the machine.") || !strings.Contains(got, "Type help for commands.") {
		t.Fatal(got)
	}
	m.expect("api on", "The machine has no password yet. Choose one with the command password.\n")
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
	if !strings.Contains(got, "\nThe password is set.") || !strings.Contains(got, "Type help for commands.") || strings.Contains(got, secret) {
		t.Fatal(got)
	}
	if online := os.Getenv("NETWORK") == "on"; online != (findPrint(got) != "") {
		t.Fatal(got)
	}
	record := func() string {
		t.Helper()
		m.send("cat password")
		return strings.Split(m.until(prompt), "\n")[1]
	}
	if !password.Check(record(), secret) {
		t.Fatal("another password")
	}
	m.expect("api off", "The management service is off. Start it with api on.\n")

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
	m.expect("cat keyboard", "ch\n")
	m.stop()
}

// chooseByKeys sets a password with a keyboard whose layout nobody has chosen.
func chooseByKeys(m *machine, command qemuCommand) {
	m.t.Helper()
	m.expect("rm keyboard", "") // where until answered the question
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
	m.send("cat password")
	if got := m.until(prompt); !password.Check(strings.Split(got, "\n")[1], "yößz1234") {
		m.t.Fatal("another password than on the keys")
	}
	m.expect("keyboard", "The USB keyboard has the layout German.\n")
}

// Sessions end with a new password, also those that programs have.
func TestNewPassword(t *testing.T) {
	if os.Getenv("NETWORK") != "on" {
		t.Skip("run make test-management")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path)
	port := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:8443", port), 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	print := findPrint(m.choose(secret))
	if print == "" {
		t.Fatal("no address after the choice of a password")
	}
	r := newRemote(t, port)
	for _, c := range []struct{ password, print, want string }{
		{"wrong horse", print, "not the password"},
		{secret, strings.Repeat("00:", 31) + "00", "another certificate"},
		{secret, "", "give the fingerprint"},
	} {
		args := []string{"login", r.address}
		if c.print != "" {
			args = append(args, c.print)
		}
		if out, err := r.try(c.password, "", args...); err == nil || !strings.Contains(out, c.want) {
			t.Fatalf("%v: %q, want %q", err, out, c.want)
		}
	}
	r.login(print)
	if out, err := r.try("", "", "run", "password"); err != nil || !strings.Contains(out, "unavailable on this console") {
		t.Fatalf("%v: %q", err, out)
	}
	if got := m.choose(secret + " two"); !strings.Contains(got, "The new password is set.") {
		t.Fatal(got)
	}
	if again := m.print(); again != print {
		t.Fatalf("the certificate changed from %s to %s", print, again)
	}
	for i := 0; ; i++ {
		out, err := r.try("", "", "guests")
		if err != nil && strings.Contains(out, "log in to") {
			break
		}
		if i == 40 {
			t.Fatalf("the session goes on: %v %s", err, out)
		}
		time.Sleep(250 * time.Millisecond)
	}
	if out, err := r.try(secret, "", "guests"); err == nil || !strings.Contains(out, "not the password") {
		t.Fatalf("the old password: %v %s", err, out)
	}
	if out, err := r.try(secret+" two", "", "guests"); err != nil {
		t.Fatalf("the new password: %v %s", err, out)
	}
	// It logged in with this command, and goes on without the password.
	if out, err := r.try("", "", "logout"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := r.try("", "", "guests"); err == nil {
		t.Fatal(out)
	}
	m.stop()
}

// logIn returns what the requests of a page, or of a program, send from then on.
func logIn(client *http.Client, url, password string, program bool) (string, error) {
	resp, err := client.Post(url+"/v1/session", "application/json", strings.NewReader(fmt.Sprintf(`{"password":%q,"program":%v}`, password, program)))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var in struct{ Session string }
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d", resp.StatusCode)
	}
	err = json.NewDecoder(resp.Body).Decode(&in)
	return "Session " + in.Session, err
}
