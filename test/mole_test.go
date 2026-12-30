//go:build integration

package test

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/mole/moletest"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Mole works on a machine with no password and with SSH off. With the host
// tools in the image, sessions are in Zsh and system mole sets it up.
func TestMole(t *testing.T) {
	if os.Getenv("NETWORK") != "on" {
		t.Skip("needs a network")
	}
	zsh := os.Getenv("TEST_HOST_SHELL") != ""
	c := moletest.Start("10.0.2.2")
	defer c.Close()
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "16384")
	elf := filepath.Join(t.TempDir(), "echo.elf")
	build := exec.Command("go", "build", "-o", elf, "./echo")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+os.Getenv("TEST_ARCH"))
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	image(t, "import-image", path, "echo", elf)
	remote := newHost(t, freePort(t))
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", "ipv6=off,hostfwd=tcp:"+remote.address+"-:22", 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	m.choose(secret)
	remote.login(m.print())
	run := remote.run
	refused := func(line, in, want string) {
		t.Helper()
		if out, err := remote.command(line, in); err == nil || !strings.Contains(out+err.Error(), want) {
			t.Fatalf("%s: %q %v", line, out, err)
		}
	}
	const none = "This machine is not in Mole. Create an enrollment for Linux there, then use mole join.\n"
	if out := run("mole"); out != none {
		t.Fatal(out)
	}
	refused("mole join http://a "+c.Token, "", "usage: mole")
	refused("mole leave", "", "not in Mole")
	remote.put("/ca.pem", strings.NewReader(string(c.CA)))
	token := c.Token
	wrong := strings.Repeat("0", 64)
	if zsh {
		refused("system mole join --ca /ca.pem "+c.URL, "short\n", "not a token")
		refused("system mole join --ca /ca.pem "+c.URL, wrong+"\n", "Joining Mole failed: the token is wrong")
		// At a terminal it asks, and shows what somebody types.
		s, err := remote.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		if err := s.RequestPty("xterm", 24, 200, ssh.TerminalModes{}); err != nil {
			t.Fatal(err)
		}
		s.Stdin = strings.NewReader("abc123\n")
		shown, err := s.CombinedOutput("system mole join " + c.URL)
		s.Close()
		if err == nil || !strings.Contains(string(shown), "Token: ") || !strings.Contains(string(shown), "abc123") || !strings.Contains(string(shown), "not a token") {
			t.Fatalf("%q %v", shown, err)
		}
		refused("system mole join "+c.URL, token+"\n", "Name the CA file")
		if out := run("system mole"); !strings.Contains(out, "use system mole join") {
			t.Fatal(out)
		}
		out, err := remote.command("cd / && system mole join --ca ca.pem "+c.URL, token+"\n")
		if err != nil || out != "Connected to "+c.URL+"\n" {
			t.Fatalf("%q %v", out, err)
		}
	} else {
		run("mole join " + c.URL + " " + wrong + " /ca.pem")
		waitRemote(t, remote, "mole", "Joining Mole failed: the token is wrong")
		run("mole join " + c.URL + " " + token + " /ca.pem")
		waitRemote(t, remote, "mole", "Connected to "+c.URL)
	}
	refused("mole join "+c.URL+" "+wrong, "", "in Mole already")

	// Nobody can read the keys, or use the token's file.
	for _, name := range []string{"etc/mole/key", "etc/mole/join", "etc/mole/conf"} {
		if out, err := remote.command("console", "cat /"+name+"\nexit\n"); err == nil && !strings.Contains(out, "error") {
			t.Fatalf("%s: %q", name, out)
		}
		s := remote.transfer()
		if f, err := s.Open("/" + name); err == nil {
			f.Close()
			t.Fatal("SFTP opened " + name)
		}
		s.Close()
	}

	// From here on there is only Mole.
	remote.command("ssh off", "")
	remote.disconnect()
	wait := func(g *moletest.Grant, want string) {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			state, problem := c.State(g)
			if state == want {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("grant is %q, not %q: %s", state, want, problem)
			}
		}
	}
	open := func(g *moletest.Grant) *sshHost {
		t.Helper()
		wait(g, "active")
		conn, err := c.SSH(g, "", nil, 20*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return &sshHost{t: t, Client: conn}
	}
	g := c.Add(c.NewGrant(10 * time.Minute))
	h := open(g)
	if out := h.run("ssh"); !strings.Contains(out, "SSH and SFTP are off.") {
		t.Fatal(out)
	}
	if out := h.run("mole"); out != "Connected to "+c.URL+"\n" {
		t.Fatal(out)
	}
	if out := h.run("log moled"); !regexp.MustCompile(`"ada@example\.com" connected, grant ` + g.ID()).MatchString(out) {
		t.Fatal(out)
	}
	if zsh {
		if out := h.run("echo $USER $SHELL"); out != "root /bin/zsh\n" {
			t.Fatal(out)
		}
	}
	h.put("/notes", strings.NewReader("over Mole"))
	s, err := sftp.NewClient(h.Client)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := s.Stat("/notes"); err != nil || info.Size() != 9 {
		t.Fatal(info, err)
	}
	if _, err := h.Dial("tcp", "127.0.0.1:8443"); err == nil {
		t.Fatal("reached a port")
	}
	beat, facts, _ := c.Beat()
	if beat["hostname"] != "capybara" || facts == nil {
		t.Fatal(beat, facts)
	}
	// Tunnels lead to ports that are enabled and that a workload publishes.
	h.run("write echo.vm guest=native image=echo forward=8888:8888")
	h.run("start echo")
	waitRemote(t, h, "log echo", "echo service ready")
	if zsh {
		if out := h.run("system mole ports '8888=My shop' 22"); out != "Mole offers these ports of workloads:\n8888=My shop\n22\n" {
			t.Fatal(out)
		}
	} else {
		h.run("mole ports 8888=My shop,22")
	}
	if out := h.run("mole ports"); out != "Mole offers these ports of workloads:\n8888=My shop\n22\n" { // the file as it is
		t.Fatal(out)
	}
	for port, want := range map[int]string{8888: "tcp reply\n", 22: ""} {
		g := c.NewTunnel(port, 10*time.Minute)
		// The machine has to tell the controller about a port first.
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			if beat, _, _ := c.Beat(); len(beat["services"].([]any)) == 3 {
				break
			} else if time.Now().After(end) {
				t.Fatal(beat)
			}
		}
		wait(c.Add(g), "active")
		conn, err := c.Connect(g, 5*time.Second)
		if want == "" {
			if err == nil {
				t.Fatal("a tunnel to a port of the machine itself")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := io.ReadAll(conn); string(b) != want {
			t.Fatalf("port %d: %q", port, b)
		}
		conn.Close()
		h.run("mole ports off")
		wait(g, "cleaned")
		h.run("mole ports 8888=My shop,22")
	}
	h.run("mole ports off")
	h.run("kill echo")
	c.Revoke(g)
	h.Client.Wait()
	wait(g, "cleaned")

	// The enrollment survives a restart, and connects by itself.
	m.stop()
	m = boot(t, diskArgs(path)...)
	h = open(c.Add(c.NewGrant(10 * time.Minute)))
	c.Unenroll()
	h.Client.Wait()
	if zsh {
		return // the console is a shell of another kind here
	}
	m.until(prompt)
	waitCommand(t, m, "mole", "The controller has unenrolled this machine.\n"+none)
	waitCommand(t, m, "logs", "Mole: The controller has unenrolled this machine.")
	m.expect("cat etc/mole/conf", "error: file not found\n")
}

func waitRemote(t *testing.T, h *sshHost, line, want string) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		out := h.run(line)
		if strings.Contains(out, want) {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%s: %q, not %q", line, out, want)
		}
	}
}
