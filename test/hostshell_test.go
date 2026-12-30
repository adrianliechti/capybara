//go:build integration

package test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/hostboot"
	"github.com/adrianliechti/capybara/internal/media"
	"github.com/adrianliechti/capybara/internal/media/testdata"
	"github.com/adrianliechti/capybara/internal/status"
	"github.com/adrianliechti/capybara/internal/update"
	"golang.org/x/crypto/ssh"
)

// The actual SSH server and the native processes share an emulated
// kernel. Use the machine's displayed host key and a new, disposable disk.
func TestHostShell(t *testing.T) {
	if os.Getenv("TEST_HOST_SHELL") == "" || os.Getenv("TEST_BOARD") != "" {
		t.Skip("run make test-host-shell HOST_TOOLS=...")
	}
	if os.Getenv("NETWORK") != "on" {
		t.Fatal("test-host-shell needs NETWORK=on")
	}
	port := freePort(t)
	forward := fmt.Sprintf("ipv6=off,restrict=on,hostfwd=tcp:127.0.0.1:%d-:22", port)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", forward, 1))
	file := filepath.Join(t.TempDir(), "host.img")
	defaultDisk(t, file)
	m := boot(t, diskArgs(file)...)
	m.until(zshPrompt)
	m.bootedZsh = true
	localShell(t, m)
	m.choose(secret)
	h := newHost(t, port)
	print := m.print()
	m.send("zsh")
	m.until(zshPrompt)
	h.login(print)
	t.Log("SSH is ready")
	require := func(c, want string) {
		t.Helper()
		if got := h.run(c); got != want {
			t.Fatalf("%q: %q, want %q", c, got, want)
		}
	}
	require("echo $USER $SHELL; whoami", "root /bin/zsh\nroot\n")
	require("echo shell-private-marker", "shell-private-marker\n")
	events := h.run("system logs")
	if !strings.Contains(events, "Capybara OS  /  "+os.Getenv("TEST_ARCH")) || !strings.Contains(events, "WFS2 mounted") ||
		strings.Contains(events, secret) || strings.Contains(events, "shell-private-marker") {
		t.Fatal("missing system events or unexpected console input in the log")
	}
	require("system logs -n 0", "")
	require("system logs -n 1", h.run("system logs | tail -n 1"))
	require("system logs -n 99999", events)
	require("logs", events)
	for _, cmd := range []string{"system logs -n", "system logs -n -1", "system logs -n abc", "system logs --json", "system logs extra"} {
		if _, err := h.command(cmd, ""); err == nil {
			t.Fatalf("accepted %s", cmd)
		}
	}
	t.Log("system log, tail selection, pipes and separation from input passed")
	names := append(slices.Clone(hostboot.Management[:]), hostboot.Names[1:]...)
	names = append(names, hostboot.Applets[:]...)
	slices.Sort(names)
	require("ls -1 /bin", strings.Join(names, "\n")+"\n")
	help := h.run("help")
	if !strings.Contains(help, "system help") || !strings.Contains(help, "ls -la") {
		t.Fatal(help)
	}
	for _, name := range names {
		if !slices.Contains(strings.Fields(help), name) {
			t.Fatalf("help missing %s", name)
		}
	}
	require("enable | wc -l", "101\n")
	require("whence -w echo printf pwd ls system", "echo: builtin\nprintf: builtin\npwd: builtin\nls: command\nsystem: command\n")
	require("whence -w mola timmy", "mola: command\ntimmy: command\n")
	require("timmy --help | head -1", "timmy run [OPTIONS] IMAGE [COMMAND [ARG...]]\n")
	require("mola --help | head -1", "Usage: mola\n")
	for _, c := range []string{"mola extra", "timmy invalid", "exec -a timmy /bin/mola help", "exec -a system /bin/timmy ps"} {
		if _, err := h.command(c, ""); err == nil {
			t.Fatalf("unexpected launcher access: %s", c)
		}
	}
	applets := slices.Clone(hostboot.Applets[:])
	slices.Sort(applets)
	require("coreutils --list | sort", strings.Join(applets, "\n")+"\n")
	require("mkdir /work && cd /work && echo hello > words && cat words", "hello\n")
	require("system web", "The web console is off. Start it with system web on.\n")
	require("web", "The web console is off. Start it with web on.\n")
	require("system nfs", "NFS is off. Use system nfs on to start.\n")
	if got := h.run("system nfs on"); !strings.Contains(got, "No exports. Use system nfs add ") {
		t.Fatal(got)
	}
	if _, err := h.command("system nfs add work /work", ""); err == nil {
		t.Fatal("system accepted a share without a client rule")
	}
	if got := h.run("system nfs add work /work 10.0.2.2"); !strings.Contains(got, "/work  /work  10.0.2.2  read-write") {
		t.Fatal(got)
	}
	if got := h.run("nfs remove work"); !strings.Contains(got, "No exports.") {
		t.Fatal(got)
	}
	if got := h.run("system nfs add / / '*'"); !strings.Contains(got, "/  /  *  read-write") {
		t.Fatal(got)
	}
	require("system nfs off", "NFS is off.\n")
	metadata := func(path string) (int64, int64) {
		t.Helper()
		out := strings.Fields(h.run("stat -c '%s %Y' " + path))
		if len(out) != 2 {
			t.Fatalf("stat %s: %v", path, out)
		}
		size, err := strconv.ParseInt(out[0], 10, 64)
		when, clockErr := strconv.ParseInt(out[1], 10, 64)
		if err != nil || clockErr != nil || size <= 0 || when < 1577836800 {
			t.Fatalf("stat %s: %v", path, out)
		}
		return size, when
	}
	for _, path := range []string{"/", "/bin", "/dev", "/etc", "/mnt", "/proc", "/bin/ls", "/etc/hostname", "/etc/terminfo/c/capybara", "/work/words"} {
		metadata(path)
	}
	before, _ := metadata("/work")
	require("touch /work/another", "")
	if after, _ := metadata("/work"); after <= before {
		t.Fatalf("directory size stayed at %d after adding another file", before)
	}
	require("touch -d @0 /work/another && stat -c '%s %Y' /work/another", "0 0\n")
	require("rm /work/another", "")
	t.Log("file and directory sizes, timestamps and explicit epoch passed")
	require("pwd", "/\n")
	require("cat /work/words | grep hello | sed s/hello/good/ | awk '{print $1}'", "good\n")
	require("cd /etc && cat hostname && ls -1 ../dev | grep '^null$'", "capybara\nnull\n")
	require("cd /proc && cat mounts", "/dev/main / wfs2 rw 0 0\n")
	require("exec 3</work/words; readlink /proc/self/fd/3; cat /proc/self/fd/3", "/work/words\nhello\n")
	require("ls -R / > /dev/null", "")
	require("stat -c %i /bin/zsh /bin/ls | sort -u | wc -l", "2\n")
	require("cat /bin/ls | wc -c | grep -q '^[1-9][0-9]*$'", "")
	require("if echo bad > /absent/../work/words; then exit 1; fi; cat /work/words", "hello\n")
	require("cd /work && tar -czf words.tgz words && tar -tzf words.tgz", "words\n")
	require("find /work -name words | xargs cat", "hello\n")
	h.put("/example.vm", strings.NewReader("guest=mola cpus=2"))
	if inventory := h.run("system guests --json"); !strings.Contains(inventory, "example") || strings.Contains(inventory, "zsh") {
		t.Fatalf("incorrect guest inventory: %s", inventory)
	}
	for _, c := range []string{"disk --json", "system disk --json", "system machine --json", "system volume --json", "system net --json", "system guests --json", "system update --json"} {
		if out := h.run(c); !json.Valid([]byte(out)) {
			t.Fatalf("%s: %q", c, out)
		}
	}
	t.Log("management and pipeline checks passed")
	if output, err := h.command("console", "pwd\nexit\n"); err != nil || output != "/\n" {
		t.Fatalf("recovery console %q: %v", output, err)
	}
	if output, err := h.command("", "echo $USER\ncat /work/words\n"); err != nil || output != "root\nhello\n" {
		t.Fatalf("script shell %q: %v", output, err)
	}
	s, err := h.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	var out, diagnostic bytes.Buffer
	s.Stdout, s.Stderr = &out, &diagnostic
	err = s.Run("echo first; echo second >&2; exit 23")
	var code *ssh.ExitError
	if !errors.As(err, &code) || code.ExitStatus() != 23 || out.String() != "first\n" || diagnostic.String() != "second\n" {
		t.Fatalf("stdout %q, stderr %q, status %v", out.String(), diagnostic.String(), err)
	}
	s.Close()
	data := bytes.Repeat([]byte("\x00a\r\n\x03\xff\x1b\x04"), 128<<10)
	out.Reset()
	if err = h.exec("cat", bytes.NewReader(data), &out); err != nil || !bytes.Equal(data, out.Bytes()) {
		t.Fatalf("binary stream %d: %v", out.Len(), err)
	}
	t.Log("recovery, stdin, stdout, stderr and status passed")
	h.put("/work/words", strings.NewReader("replace\n"))
	require("cat /work/words", "replace\n")
	for _, path := range []string{"password", "ssh.key", "ssh.mode", ".ssh/authorized_keys", "update/capybara.update", "example.vm"} {
		if _, err := h.command("cat /"+path, ""); err == nil {
			t.Fatalf("read protected %s", path)
		}
		if _, err := h.command("echo test > /"+path, ""); err == nil {
			t.Fatalf("wrote protected %s", path)
		}
	}
	require("exec 3>>/work/words; mv /work/words /work/renamed; echo extra >&3; cat /work/renamed", "replace\nextra\n")
	require("exec 3>>/work/renamed; rm /work/renamed; echo new > /work/renamed; echo stale >&3 2>/dev/null; cat /work/renamed", "new\n")
	t.Log("protected files and open descriptors passed")
	interactiveShell(t, h)
	sshOverview(t, h)
	m.send("exit")
	m.until(prompt)
	// A client can abandon a running command without closing the connection.
	// Closing its channel must stop the command, even if it ignores stdin.
	for range 3 {
		session, err := h.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		out, err := session.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = session.Start("echo ready; while true; do :; done"); err != nil {
			t.Fatal(err)
		}
		if got, err := bufio.NewReader(out).ReadString('\n'); err != nil || got != "ready\n" {
			t.Fatalf("waiting for command %q: %v", got, err)
		}
		session.Close()
	}
	for until := time.Now().Add(5 * time.Second); ; {
		ps := h.run("ps")
		if !strings.Contains(ps, "zsh") {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("shell left after channel close: %s", ps)
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.disconnect()
	h.login(m.print())
	require("whoami", "root\n")
	// Disabling SSH closes the current connection. Exercise its recovery
	// from the independent local console on this disposable machine.
	_, _ = h.command("system ssh off", "")
	h.disconnect()
	waitCommand(t, m, "ssh", "SSH and SFTP are off.")
	m.send("zsh")
	m.until("root@capybara:/# ")
	m.send("system ssh on")
	m.until("root@capybara:/# ")
	m.send("exit")
	m.until(prompt)
	h.login(m.print())
	require("whoami", "root\n")
	t.Log("channel cleanup, local console and SSH service restart passed")
	h.disconnect()
	m.stop()
}

func localShell(t *testing.T, m *machine) {
	t.Helper()
	for _, pair := range [][2]string{
		{"ls -la", " bin\n"},
		{"ls --version", "ls (uutils coreutils)"},
		{"help", "system help"},
		{"system help", "disk, volume"},
		{"system nfs", "NFS is off."},
		{"whoami", "\nroot\n"},
		{"echo $ZSH_VERSION", "\n5.9.3\n"},
		{"echoti cub1 | wc -c", "\n1\n"},
		{"echoti el | wc -c", "\n3\n"},
		{"echoti setaf 5", "\x1b[35m"},
		{"echoti setaf 196", "\x1b[38;5;196m"},
		{"echoti setab 42", "\x1b[48;5;42m"},
		{"echoti op", "\x1b[39;49m"},
	} {
		m.send(pair[0])
		if got := m.until(zshPrompt); !strings.Contains(got, pair[1]) {
			t.Fatalf("local %q: %q", pair[0], got)
		}
	}
	m.send("exit")
	if os.Getenv("TEST_BOARD") != "" {
		m.until(zshPrompt)
		m.key(stopKey)
	}
	if got := m.until(prompt); !strings.Contains(got, "Recovery console") {
		t.Fatal(got)
	}
	m.send("help")
	if got := m.until(prompt); !strings.Contains(got, "return to Zsh") {
		t.Fatal(got)
	}
	t.Log("local ls -la, help, system help, shell exit and recovery passed")
}

func interactiveSession(t *testing.T, h *ssh.Client) (*ssh.Session, func(string), func(string)) {
	t.Helper()
	s, err := h.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err = s.RequestPty("xterm", 35, 110, ssh.TerminalModes{}); err != nil {
		t.Fatal(err)
	}
	in, err := s.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Shell(); err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 8)
	go func() {
		defer close(seen)
		buf := make([]byte, 8192)
		for {
			n, e := out.Read(buf)
			if n != 0 {
				select {
				case seen <- string(buf[:n]):
				case <-t.Context().Done():
					return
				}
			}
			if e != nil {
				return
			}
		}
	}()
	var all string
	expect := func(text string) {
		t.Helper()
		timeout := time.After(25 * time.Second)
		for !strings.Contains(all, text) {
			select {
			case more, ok := <-seen:
				if !ok {
					t.Fatalf("closed waiting for %q: %q", text, all)
				}
				all += more
			case <-timeout:
				t.Fatalf("timeout waiting for %q: %q", text, all)
			}
		}
		_, all, _ = strings.Cut(all, text)
	}
	send := func(text string) {
		t.Helper()
		if _, err := io.WriteString(in, text); err != nil {
			t.Fatal(err)
		}
	}
	return s, send, expect
}

func interactiveShell(t *testing.T, h *sshHost) {
	t.Helper()
	s, send, expect := interactiveSession(t, h.Client)
	defer s.Close()
	expect("root@capybara:/# ")
	send("cd /work\n")
	expect("root@capybara:/work# ")
	send("echo abXY\x08\x7fcd\n")
	expect("abcd")
	expect("root@capybara:/work# ")
	if got := h.run("pwd"); got != "/\n" {
		t.Fatalf("shared cwd %q", got)
	}
	if err := s.WindowChange(40, 123); err != nil {
		t.Fatal(err)
	}
	// WindowChange is asynchronous. Wait for ZLE to redraw at the new size.
	expect("root@capybara:/work# ")
	send("echo size=$LINES,$COLUMNS\n")
	expect("size=40,123")
	expect("root@capybara:/work# ")
	send("cat\n")
	expect("cat")
	send("within-pty\n")
	expect("within-pty")
	expect("within-pty")
	send("\x03")
	expect("root@capybara:/work# ")
	send("exit 0\n")
	if err := s.Wait(); err != nil {
		t.Fatal(err)
	}
	t.Log("PTY, both Backspace encodings, window size, concurrent SSH and Ctrl-C passed")
}

func sshOverview(t *testing.T, h *sshHost) {
	t.Helper()
	c, err := h.dialUser("console", h.fingerprint, secret)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, action := range []string{"exec", "sftp", "no-pty"} {
		x, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		switch action {
		case "exec":
			err = x.Run("whoami")
		case "sftp":
			err = x.RequestSubsystem("sftp")
		case "no-pty":
			if err = x.Shell(); err == nil {
				err = x.Wait()
			}
		}
		x.Close()
		if err == nil {
			t.Fatalf("console accepted %s", action)
		}
	}
	s, send, expect := interactiveSession(t, c)
	defer s.Close()
	expect("\x1b[?1049h")
	expect("Capybara OS")
	expect("Build ")
	if os.Getenv("TEST_BOARD") == "pi5" {
		expect("Raspberry Pi 5")
		expect("GiB memory")
		expect("MHz")
	}
	expect("ssh root@10.0.2.15")
	expect("F2  Recovery")
	expect("Ctrl-D  Logout")
	expect(zshPrompt)
	if err := s.WindowChange(26, 95); err != nil {
		t.Fatal(err)
	}
	expect("Remote access")
	expect(zshPrompt)
	send("e")
	expect(zshPrompt)
	send("cho first=$USER,$COLUMNS,$LINES\r")
	expect("first=root,95,26")
	expect(zshPrompt)
	send("cd /mnt && export OLD_SESSION=stale\r")
	expect("root@capybara:/mnt# ")
	if got := h.run("pwd"); got != "/\n" {
		t.Fatal(got)
	}
	send("exit 7\r")
	expect("Remote access")
	expect(zshPrompt)
	send("\x1bO")
	send("Q")
	expect(prompt)
	send("timmy\r")
	expect("Run that command in Zsh.")
	expect(prompt)
	send("exit\r")
	expect("Remote access")
	expect(zshPrompt)
	send("echo session=${OLD_SESSION:-fresh}\r")
	expect("session=fresh")
	expect(zshPrompt)
	send("\x04")
	expect("Remote access")
	expect(zshPrompt)
	send("\x04")
	expect("\x1b[?1049l")
	if err := s.Wait(); err != nil {
		t.Fatal(err)
	}
	t.Log("console@ overview, resize, first key, F2, exit, Ctrl-D and root isolation passed")
}

// Exercise the same foreground stream on both sides of an SSH connection,
// including a guest that ends between reads and one that fills its log.
func TestBoardHostLaunchers(t *testing.T) {
	if os.Getenv("TEST_HOST_SHELL") == "" || os.Getenv("TEST_BOARD") == "" {
		t.Skip("needs a Pi image with host tools")
	}
	hub := newRegistry(t)
	port := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22", port), 1))
	m, _ := bootCard(t, "default")
	h := newHost(t, port)
	h.login(findPrint(m.choose(secret)))
	m.guestShell()
	s, send, expect := interactiveSession(t, h.Client)
	defer s.Close()
	expect(zshPrompt)
	send("mola\r")
	expect("Debian GNU/Linux")
	expect(linux)
	send("uname -m\r")
	expect("aarch64")
	expect(linux)
	m.ask(zshPrompt, "echo $SHELL", "\n/bin/zsh\n")
	send("exit\r")
	expect(zshPrompt)
	send("timmy run -it " + hub.at + "box\r")
	expect(box)
	send("cat /etc/motd\r")
	expect("second")
	expect(box)
	send("exit 7\r")
	expect(zshPrompt)
	send("echo result=$?\r")
	expect("result=7")
	expect(zshPrompt)
	send("timmy run " + hub.at + "box cat /etc/motd\r")
	expect("Downloading ")
	expect("\r\nsecond\r\n")
	expect(zshPrompt)
	send("exit 0\r")
	if err := s.Wait(); err != nil {
		t.Fatal(err)
	}
	run := "timmy run " + hub.at + "box sh -c "
	if out := h.run(run + "'i=0; while [ $i -lt 5000 ]; do echo output$i; i=$((i+1)); done' | wc -l"); strings.TrimSpace(out) != "5000" {
		t.Fatal(out)
	}
	if out, err := h.command(run+"'echo final; exit 7'", ""); err == nil || out != "final\n" {
		t.Fatalf("foreground status and final output %q: %v", out, err)
	} else {
		var status *ssh.ExitError
		if !errors.As(err, &status) || status.ExitStatus() != 7 {
			t.Fatal(err)
		}
	}
	if out := h.run("system guests --json"); out != "[]\n" {
		t.Fatal(out)
	}
	t.Log("separate local and SSH terminals, interactive Debian, Timmy, pipeline and final status passed")
	h.disconnect()
	m.leaveGuestShell()
	m.stop()
}

// Pause a real shell with live descriptors while another client changes
// the namespace or the disk. The shell must resume in the same process.
func whileOpen(t *testing.T, h *sshHost, before, after string, change func()) {
	t.Helper()
	s, err := h.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	in, err := s.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Start(before + " && echo opened && read -r reply; " + after + "; echo done"); err != nil {
		t.Fatal(err)
	}
	stream := bufio.NewReader(out)
	if got, err := stream.ReadString('\n'); err != nil || got != "opened\n" {
		t.Fatalf("opening USB file %q: %v", got, err)
	}
	change()
	if _, err = io.WriteString(in, "resume\n"); err != nil {
		t.Fatal(err)
	}
	if got, err := stream.ReadString('\n'); err != nil || got != "done\n" {
		t.Fatalf("resuming the shell %q: %v", got, err)
	}
	if err = s.Wait(); err != nil {
		t.Fatal(err)
	}
}

// The selector itself is a link. Inside it, "." must name a directory
// and getcwd must return the mount path that df sees in the mount table.
func checkHostAlias(t *testing.T, h *sshHost, key, target string) {
	t.Helper()
	if got := h.run("readlink " + key); got != target+"\n" {
		t.Fatalf("readlink %s: %q", key, got)
	}
	if got := h.run("cd " + key + " && /bin/pwd -P && stat -c %F . " + key + "/. " + key + "/"); got != target+"\ndirectory\ndirectory\ndirectory\n" {
		t.Fatalf("directory through %s: %q", key, got)
	}
	if got := h.run("cd " + key + " && df -hT ."); !strings.HasSuffix(got, " "+target+"\n") {
		t.Fatalf("df through %s: %q", key, got)
	}
}

func hostWithUSB(t *testing.T, image func(*testing.T) string) (*machine, *sshHost) {
	t.Helper()
	if os.Getenv("TEST_HOST_SHELL") == "" || os.Getenv("TEST_BOARD") == "" {
		t.Skip("needs a Pi image with host tools")
	}
	port := freePort(t)
	forward := fmt.Sprintf("ipv6=off,restrict=on,hostfwd=tcp:127.0.0.1:%d-:22", port)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", forward, 1))
	m, _ := bootCard(t, "default", usbStick(image(t))...)
	h := newHost(t, port)
	h.login(findPrint(m.choose(secret)))
	return m, h
}

// Use the same external disk as the management console and SFTP tests.
// Only exFAT has an unambiguous label. The other three need their IDs.
func TestBoardHostExternalFiles(t *testing.T) {
	m, h := hostWithUSB(t, mixedUSB)
	defer h.disconnect()
	var disks []status.Drive
	if err := json.Unmarshal([]byte(h.run("system disk --json")), &disks); err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{}
	for _, disk := range disks {
		for _, v := range disk.Filesystems {
			paths[v.System] = "/mnt/by-uuid/" + v.UUID
		}
	}
	if len(paths) != 4 {
		t.Fatal(disks)
	}
	require := func(command, want string) {
		t.Helper()
		if out := h.run(command); out != want {
			t.Fatalf("%q returned %q, want %q", command, out, want)
		}
	}
	fail := func(command string) {
		t.Helper()
		if out, err := h.command(command, ""); err == nil {
			t.Fatalf("unexpected success running %q: %q", command, out)
		}
	}
	const root = "/mnt/SHARE"
	key := paths["exFAT"]
	require("ls -1 /mnt | sort", "SHARE\nby-uuid\n")
	checkHostAlias(t, h, key, root)
	fail("cd /mnt/STICK")
	fail("rmdir " + root)
	fail("rm -d " + key)
	require("cd "+paths["APFS"]+" && cat 'File With Spaces.txt' && cat docs/hello.txt", "APFS filefrom the Mac")
	require("echo ' updated' >> "+paths["APFS"]+"/docs/hello.txt", "")
	for _, table := range []string{"df -hT", "cat /proc/mounts", "cat /proc/self/mountinfo"} {
		out := h.run(table)
		for kind, path := range paths {
			if kind == "exFAT" {
				path = root
			}
			if strings.Count(out, path) != 1 || !strings.Contains(strings.ToLower(out), strings.ToLower(kind)) {
				t.Fatalf("%s missing %s at %s or duplicate mount: %s", table, kind, path, out)
			}
		}
	}
	require("echo copied > /source", "")
	for _, kind := range []string{"exFAT", "NTFS", "ext4", "APFS"} {
		dir := paths[kind]
		require("cd "+dir+" && mkdir inbox && cd inbox && cp /source 'my file' && echo appended >> 'my file' && ls -1", "my file\n")
		require("cd "+dir+" && mv 'inbox/my file' result && rmdir inbox && cat result", "copied\nappended\n")
		require("cd "+dir+" && touch -d @1861920000 result && stat -c '%s %Y' result", "16 1861920000\n")
		require("cd "+dir+" && cp result /back && cat /back && rm /back", "copied\nappended\n")
		require("cd "+dir+" && echo short > result && cat result", "short\n")
		if kind == "ext4" || kind == "APFS" {
			require("cd "+dir+" && umask 077 && mkdir restricted && echo x > restricted/file && stat -c %a restricted restricted/file", "700\n600\n")
			require("cd "+dir+" && chmod 640 restricted/file && stat -c %a restricted/file && rm -r restricted", "640\n")
		}
	}
	name := strings.Repeat("Zürich ", 12) + "🐾.bin"
	data := bytes.Repeat([]byte("hello\x00\xff"), 30001)
	h.put(key+"/"+name, bytes.NewReader(data))
	require("cd "+root+" && cat '"+name+"' | sha256sum | cut -d ' ' -f 1", fmt.Sprintf("%x\n", sha256.Sum256(data)))
	require("cd "+root+" && find . -name '*.bin' && rm '"+name+"'", "./"+name+"\n")
	require("cd "+root+" && ls -A", "result\n")
	fail("cd " + root + " && cp result RESULT")
	require("stat -c '%d %i' "+root+"/result "+key+"/result | sort -u | wc -l", "1\n")
	require("stat -c '%d %i' "+root+"/RESULT "+key+"/result | sort -u | wc -l", "1\n")
	require("cd "+root+" && exec 3>>result && mv result next && echo moved >&3 && cat next", "short\nmoved\n")
	require("cd "+root+" && exec 3>>next && rm next && echo new > next; echo stale >&3 2>/dev/null; cat next", "new\n")
	require("cd "+root+" && mv next /copy && cat /copy && mv /copy result", "new\n")
	m.guestShell()
	m.ask(zshPrompt, "(cd "+root+" && cat result)", "\nnew\n")
	m.leaveGuestShell()
	// A directory move must update both the cwd and child's path, even
	// when the SFTP client uses the UUID and a different spelling.
	require("cd "+root+" && mkdir inbox && echo old > inbox/item", "")
	whileOpen(t, h, "cd "+root+"/inbox && exec 3>>item", "echo moved >&3; echo cwd >>item", func() {
		c := h.transfer()
		defer c.Close()
		if err := c.Rename(key+"/INBOX", key+"/renamed"); err != nil {
			t.Fatal(err)
		}
	})
	require("cat "+root+"/renamed/item", "old\nmoved\ncwd\n")
	whileOpen(t, h, "exec 3>>"+root+"/renamed/item", "echo stale >&3", func() {
		h.put(key+"/RENAMED/ITEM", strings.NewReader("replaced\n"))
	})
	require("cat "+root+"/renamed/item", "replaced\n")
	whileOpen(t, h, "cd "+root+" && exec 3>>result && exec 4>>"+key+"/result", "echo stale >&3; echo stale >&4; echo stale >>result", func() {
		h.run("disk unmount usb")
		require("ls -1 /mnt", "by-uuid\n")
		h.run("disk mount usb")
	})
	require("cat "+root+"/result", "new\n")
	h.run("disk unmount usb")
	fail("cd " + root)
	h.run("disk mount usb ro")
	fail("echo nope > " + paths["APFS"] + "/docs/hello.txt")
	require("cat "+paths["APFS"]+"/docs/hello.txt", "from the Mac updated\n")
	require("cat "+key+"/result", "new\n")
	fail("rm " + root + "/result")
	fail("echo bad > " + key + "/result")
	fail("mkdir " + root + "/new")
	require("cat "+root+"/result", "new\n")
	h.disconnect()
	m.stop()
}

// Populate a formatter image before boot so the test measures listing
// across the native and SFTP buffers without thousands of USB writes.
type directoryImage []byte

func (d directoryImage) Sectors() uint64 { return uint64(len(d) / block.SectorSize) }
func (d directoryImage) ReadOnly() bool  { return false }
func (d directoryImage) Flush() bool     { return true }
func (d directoryImage) Read(at uint64, b []byte) bool {
	return block.Valid(d.Sectors(), at, len(b)) && copy(b, d[at*block.SectorSize:]) == len(b)
}
func (d directoryImage) Write(at uint64, b []byte) bool {
	return block.Valid(d.Sectors(), at, len(b)) && copy(d[at*block.SectorSize:], b) == len(b)
}

func largeDirectoryUSB(t *testing.T) (string, string, []string) {
	t.Helper()
	want := make([]string, fs.MaxFiles+31)
	d := directoryImage(mediaimage.Read(t, "exFAT"))
	v := new(media.Volume)
	if r := v.Mount(d, block.Part{Sectors: d.Sectors(), System: "exFAT"}, false); r != fs.OK {
		t.Fatal(r)
	}
	key := "/mnt/by-uuid/" + string(v.ID())
	if r := v.Create([]byte("many"), true, 0755, 0); r != fs.OK {
		t.Fatal(r)
	}
	for i := range want {
		want[i] = fmt.Sprintf("item-%06d", i)
		if r := v.Create([]byte("many/"+want[i]), false, 0644, 0); r != fs.OK {
			t.Fatal(i, r)
		}
	}
	path := filepath.Join(t.TempDir(), "large.img")
	if err := os.WriteFile(path, d, 0600); err != nil {
		t.Fatal(err)
	}
	return path, key, want
}

func TestBoardHostLargeDirectory(t *testing.T) {
	var key string
	var want []string
	m, h := hostWithUSB(t, func(t *testing.T) string {
		var path string
		path, key, want = largeDirectoryUSB(t)
		return path
	})
	defer h.disconnect()
	dir := key + "/many"
	if got := h.run("cd " + dir + " && /bin/pwd -P && df -hT ."); !strings.HasPrefix(got, "/mnt/STICK/many\n") || !strings.HasSuffix(got, " /mnt/STICK\n") {
		t.Fatalf("wrong mount for %s: %q", dir, got)
	}
	if got := h.run("cd " + dir + " && ls -1A | sort"); got != strings.Join(want, "\n")+"\n" {
		t.Fatalf("Zsh returned %d entries, expected %d matching names", strings.Count(got, "\n"), len(want))
	}
	c := h.transfer()
	entries, err := c.ReadDir(dir)
	c.Close()
	if err != nil || len(entries) != len(want) {
		t.Fatalf("SFTP returned %d entries, expected %d: %v", len(entries), len(want), err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	slices.Sort(names)
	if !slices.Equal(names, want) {
		t.Fatal("SFTP and Zsh returned different names")
	}
	h.disconnect()
	m.stop()
}

// A second mount of the very same disk can have the same USB slot, label,
// UUID and WFS2 node numbers. A descriptor from the previous mount is stale.
func TestHostShellUSB(t *testing.T) {
	if os.Getenv("TEST_HOST_SHELL") == "" || os.Getenv("TEST_BOARD") == "" {
		t.Skip("run on a Pi card with HOST_TOOLS")
	}
	path := filepath.Join(t.TempDir(), "stick.img")
	usbImage(t, path, "1024")
	key := "/mnt/by-uuid/" + strings.TrimSpace(diskTool(t, "uuid", path))
	socket := controlSocket(t)
	ports, opts := usbPorts()
	opts = append(append(opts, usbNode("stick", path, "")...), "-qmp", "unix:"+socket+",server=on,wait=off")
	port := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,restrict=on,hostfwd=tcp:127.0.0.1:%d-:22", port), 1))
	sd := filepath.Join(t.TempDir(), "sd.img")
	defaultDisk(t, sd)
	opts = append(opts, "-drive", "if=sd,format=raw,file="+sd, "-device", "usb-kbd,"+ports[1])
	m := boot(t, opts...)
	banner := m.until(zshPrompt)
	checkKernel(t, banner)
	if !strings.Contains(banner, "keyboard (US layout)") || strings.Contains(banner, "WFS2 mounted") || strings.Contains(banner, "Type help") {
		t.Fatal(banner)
	}
	m.bootedZsh = true
	q := control(t, socket)
	// Use actual USB key events at the first prompt, before any recovery
	// command. Confirm the output reaches the framebuffer and serial line.
	before := brightPixels(t, q)
	pressKeys(q, "l", "s", "spc", "minus")
	initial := captureScreen(t, q)
	pressKeys(q, "l", "a", "backspace", "backspace")
	edited := captureScreen(t, q)
	if !bytes.Equal(initial, edited) {
		t.Fatal("two Backspaces failed to restore the ls - line and cursor")
	}
	pressKeys(q, "l", "a", "ret")
	if got := m.until(zshPrompt); !strings.Contains(got, " bin\n") || strings.Contains(got, "file not found") {
		t.Fatalf("USB Backspace editing: %q", got)
	}
	pressKeys(q, "h", "e", "l", "p", "ret")
	if got := m.until(zshPrompt); !strings.Contains(got, "system help") || !strings.Contains(got, "ls -la") {
		t.Fatal(got)
	}
	if after := brightPixels(t, q); before < 500 || after <= before {
		t.Fatalf("framebuffer before %d, after %d", before, after)
	}
	t.Log("USB Backspace restored the exact framebuffer, ls -la and help passed")
	localShell(t, m)
	plug := func() {
		bus, slot, _ := strings.Cut(strings.TrimPrefix(ports[0], "bus="), ",port=")
		q("device_add", map[string]any{"id": "stick", "driver": "usb-storage", "bus": bus, "port": slot, "drive": "stick-data"})
		m.appears(mounted + "1014\n")
	}
	plug()
	h := newHost(t, port)
	h.login(findPrint(m.choose(secret)))
	sshOverview(t, h)
	main := strings.TrimSpace(h.run("for d in /mnt/by-uuid/*; do [[ $(readlink $d) == / ]] && echo $d; done; true"))
	if !strings.HasPrefix(main, "/mnt/by-uuid/") || len(main) != len("/mnt/by-uuid/")+36 {
		t.Fatalf("wrong root alias %q", main)
	}
	for _, path := range []string{"password", "ssh.key", "update/capybara.update", ".ssh/authorized_keys", "foo.vm", "bin/ls"} {
		if _, err := h.command("cat "+main+"/"+path, ""); err == nil {
			t.Fatalf("read %s through the root UUID", path)
		}
		if _, err := h.command("echo bad > "+main+"/"+path, ""); err == nil {
			t.Fatalf("overwrote %s through the root UUID", path)
		}
	}
	if out := h.run("df -hT"); strings.Count(out, "wfs2") != 2 || !strings.Contains(out, "/mnt/archive") {
		t.Fatal(out)
	}
	if out := h.run("echo original > /test && cp /test /mnt/archive/note && cat " + key + "/note"); out != "original\n" {
		t.Fatal(out)
	}
	checkHostAlias(t, h, main, "/")
	checkHostAlias(t, h, key, "/mnt/archive")
	whileOpen(t, h, "cd /mnt/archive && exec 3>>note && exec 4>>"+key+"/note", "echo stale >&3; echo stale >&4; echo stale >>note", func() {
		q("device_del", map[string]any{"id": "stick"})
		m.appears("USB disk usb: it is gone.\n")
		if got := h.run("df -hT"); strings.Count(got, "wfs2") != 1 {
			t.Fatal(got)
		}
		plug()
	})
	if got := h.run("cat /mnt/archive/note"); got != "original\n" {
		t.Fatalf("stale descriptor wrote %q", got)
	}
	// Check the native management tool's verification path on a real
	// package. Only this disposable SD card receives the test upload.
	base, err := os.Open(filepath.Join(os.Getenv("TEST_CARDS"), "capybara-base.update"))
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	h.put(stagedName, base)
	if got := h.run("system update check"); !strings.Contains(got, "Verified ") {
		t.Fatalf("package check: %s", got)
	}
	h.disconnect()
	m.expect("keyboard ch", "The USB keyboard has the layout Swiss.\n")
	m.stop()

	// A configured board can have a zero byte in the UART and a disk
	// still being discovered when Zsh takes the local terminal.
	socket = controlSocket(t)
	opts = append(usbStick(path), "-qmp", "unix:"+socket+",server=on,wait=off",
		"-drive", "if=sd,format=raw,file="+sd, "-device", "usb-kbd,"+ports[1])
	m = boot(t, opts...)
	m.until("Capybara OS  /  ")
	m.key(0)
	banner = m.until(zshPrompt)
	if !strings.Contains(banner, "keyboard (Swiss layout)") {
		t.Fatal(banner)
	}
	for _, s := range []string{"^@", "Zsh on the host", "Type help", "WFS2 mounted", "USB disk usb:"} {
		if strings.Contains(banner, s) {
			t.Fatalf("unexpected boot output: %q", banner)
		}
	}
	m.bootedZsh = true
	q = control(t, socket)
	welcome := captureScreen(t, q)
	checkHostDisplay(t, welcome, true)
	if name := os.Getenv("TEST_START_SCREEN"); name != "" {
		if err := os.WriteFile(name, welcome, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The physical slash key supplies '-' on the Swiss layout.
	pressKeys(q, "l", "s", "spc", "slash")
	initial = captureScreen(t, q)
	checkHostDisplay(t, initial, false)
	pressKeys(q, "l", "a", "backspace", "backspace")
	edited = captureScreen(t, q)
	if !bytes.Equal(initial, edited) {
		t.Fatal("Swiss keyboard Backspace failed to restore the ls - line")
	}
	if name := os.Getenv("TEST_EDIT_SCREEN"); name != "" {
		if err := os.WriteFile(name, edited, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pressKeys(q, "l", "a", "ret")
	if got := m.until(zshPrompt); !strings.Contains(got, " bin\n") || strings.Contains(got, "USB disk usb:") {
		t.Fatalf("command interrupted by disk arrival: %q", got)
	}
	if name := os.Getenv("TEST_LIST_SCREEN"); name != "" {
		if err := os.WriteFile(name, captureScreen(t, q), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m.send("system logs")
	if got := m.until(zshPrompt); !strings.Contains(got, "SD card  /  WFS2 mounted") || !strings.Contains(got, mounted) || strings.Contains(got, "it is gone") {
		t.Fatalf("missing mount or previous boot in system log: %q", got)
	}
	t.Log("quiet configured boot with USB disk, Swiss keyboard, serial NUL and system logs passed")
	// Return from a different working directory with a nonzero last
	// status. The old session and its output must both be gone.
	m.send("cd /mnt && export OLD_SESSION=yes && false")
	m.until("root@capybara:/mnt# ")
	pressKeys(q, "e", "x", "i", "t", "ret")
	m.until(zshPrompt)
	restored := captureScreen(t, q)
	checkHostDisplay(t, restored, true)
	if name := os.Getenv("TEST_RETURN_SCREEN"); name != "" {
		if err := os.WriteFile(name, restored, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(restored, welcome) {
		t.Fatal("exit did not restore the original overview and prompt")
	}
	// The first character belongs to Zsh. F2 after it must not break
	// an active command or insert an escape sequence.
	pressKeys(q, "p", "f2", "w", "d", "ret")
	if got := m.until(zshPrompt); !strings.Contains(got, "\n/\n") {
		t.Fatalf("first command after exit: %q", got)
	}
	m.send("echo ${OLD_SESSION:-fresh}")
	if got := m.until(zshPrompt); !strings.Contains(got, "\nfresh\n") {
		t.Fatalf("Zsh kept the previous session: %q", got)
	}
	m.key(4) // Ctrl-D at an empty prompt
	m.until(zshPrompt)
	if !bytes.Equal(restored, captureScreen(t, q)) {
		t.Fatal("Ctrl-D did not restore the overview")
	}
	pressKeys(q, "f2")
	if got := m.until(prompt); !strings.Contains(got, "Recovery console") {
		t.Fatal(got)
	}
	m.send("zsh")
	m.until(zshPrompt)
	t.Log("USB exit and Ctrl-D restored the overview, fresh Zsh, F2 and recovery passed")
	localShell(t, m)
	m.stop()
}

// The first prompt lives on the yellow lower panel. Even a late change of
// SSH status must leave its text visible. Once typing begins, only the
// header and the prompt should be yellow. Check both modes on real pixels.
func checkHostDisplay(t *testing.T, ppm []byte, first bool) {
	t.Helper()
	var w, h int
	if _, err := fmt.Sscanf(string(ppm[:min(len(ppm), 64)]), "P6\n%d %d", &w, &h); err != nil || w < 640 || h < 400 || 3*w*h > len(ppm) {
		t.Fatal("bad Pi screen dimensions", w, h)
	}
	data := ppm[len(ppm)-3*w*h:]
	yellow := func(x, y int) bool {
		p := data[3*(w*y+x):]
		return p[0] > 200 && p[1] > 150 && p[2] < 90
	}
	if yellow(0, 0) == first || yellow(0, h-1) != first {
		t.Fatalf("wrong panel layout at first prompt=%t", first)
	}
	start := 0
	if first {
		start = h * 17 / 20
	} else {
		for start < h && yellow(0, start) {
			start++
		}
	}
	ink := 0
	for y := start; y < h; y++ {
		for x := 0; x < w/2; x++ {
			if yellow(x, y) != first {
				ink++
			}
		}
	}
	if ink < 100 {
		t.Fatalf("missing prompt at first prompt=%t (%d pixels)", first, ink)
	}
}

// Exercise a real package from an older working card. No version strings or
// checksums get patched and the original host key must survive the update.
func TestHostShellUpdate(t *testing.T) {
	if previous := os.Getenv("TEST_HOST_PREVIOUS"); previous != "" {
		t.Setenv("TEST_UPDATE", previous)
	}
	name := os.Getenv("TEST_HOST_UPDATE")
	if name == "" || os.Getenv("TEST_BOARD") == "" {
		t.Skip("set TEST_UPDATE and TEST_HOST_UPDATE to test an upgrade")
	}
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var b [block.SectorSize]byte
	if _, err = f.ReadAt(b[:], update.HeaderSector*block.SectorSize); err != nil {
		t.Fatal(err)
	}
	var head update.Header
	if !head.Read(b[:]) {
		t.Fatal("bad candidate header")
	}
	u := begun(t)
	root := u.rootAlias()
	u.good(name, string(head.Version()), "B")
	if !u.bootedZsh {
		t.Fatal("configured card did not start in Zsh after the upgrade")
	}
	u.send("zsh")
	u.until(zshPrompt)
	localShell(t, u.machine)
	if got := u.rootAlias(); got != root {
		t.Fatalf("main filesystem changed: %s to %s", root, got)
	}
	if got := u.remote.run("whoami; cat /note; echo; echo $SHELL"); got != "root\nkept\n/bin/zsh\n" {
		t.Fatal(got)
	}
	if got := u.remote.run("system update --json"); !strings.Contains(got, u.version) || !strings.Contains(got, string(head.Version())) {
		t.Fatal(got)
	}
	if got := u.remote.run("system logs"); !strings.Contains(got, "Capybara works and stays at version "+string(head.Version())+".") {
		t.Fatalf("missing update confirmation in system log: %s", got)
	}
	u.off()
}
