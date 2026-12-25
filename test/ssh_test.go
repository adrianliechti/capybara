//go:build integration

package test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func TestSSH(t *testing.T) {
	if os.Getenv("NETWORK") != "on" || os.Getenv("TEST_GUEST") != "timmy" && os.Getenv("TEST_BOARD") == "" {
		t.Skip("run make test-ssh")
	}
	hub := newRegistry(t, "echo")
	path := filepath.Join(t.TempDir(), "disk.img")
	defaultDisk(t, path)
	port, api, closed := freePort(t), freePort(t), freePort(t)
	flags := fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22,hostfwd=tcp:127.0.0.1:%d-:8443,hostfwd=tcp:127.0.0.1:%d-:8080", port, api, closed)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", flags, 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	const off = "SSH and SFTP are off. Start them with ssh on.\n"
	m.expect("ssh", off)
	m.expect("ssh on", "Set a password and start management with api on first.\n")
	https := findPrint(m.choose(secret))
	m.expect("ssh", off)
	m.ask(prompt, "ssh on", "SSH and SFTP")
	fingerprint := func() string {
		t.Helper()
		print := regexp.MustCompile(`SHA256:[A-Za-z0-9+/]{43}`).FindString(waitCommand(t, m, "ssh", "SHA256:"))
		if print == "" {
			t.Fatal("no SSH fingerprint")
		}
		return print
	}
	print := fingerprint()
	var hostKey ssh.PublicKey
	dial := func(user, text string) (*ssh.Client, error) {
		t.Helper()
		cfg := &ssh.ClientConfig{
			User: user, Auth: []ssh.AuthMethod{ssh.Password(text)},
			HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
				if ssh.FingerprintSHA256(key) != print {
					return fmt.Errorf("wrong host key")
				}
				hostKey = key
				return nil
			},
		}
		addr := fmt.Sprint("127.0.0.1:", port)
		raw, err := net.DialTimeout("tcp4", addr, 3*time.Second)
		if err != nil {
			return nil, err
		}
		raw.SetDeadline(time.Now().Add(45 * time.Second))
		conn, ch, reqs, err := ssh.NewClientConn(raw, addr, cfg)
		if err != nil {
			raw.Close()
			return nil, err
		}
		raw.SetDeadline(time.Time{})
		return ssh.NewClient(conn, ch, reqs), nil
	}
	t.Log("checking password and SSH commands")
	for _, test := range [][2]string{{"capy", "wrong"}, {"root", secret}} {
		if c, err := dial(test[0], test[1]); err == nil {
			c.Close()
			t.Fatal("accepted an invalid login")
		}
	}
	c, err := dial("capy", secret)
	if err != nil {
		m.send("log api")
		t.Fatal(err, m.until(prompt))
	}
	defer c.Close()
	run := func(line string, success bool) string {
		t.Helper()
		s, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		b, err := s.CombinedOutput(line)
		if (err == nil) != success {
			t.Fatalf("ssh %q: %q %v", line, b, err)
		}
		return strings.ReplaceAll(string(b), "\r", "")
	}
	if out := run("pwd", true); out != "/\n" {
		t.Fatal(out)
	}
	run("cat missing", false)
	run("disk label / wrong", false)
	run("disk test 0", false)
	run("ssh bogus", false)
	run("cat ssh.key", false)
	run("pwd\npoweroff", false)
	run("mkdir site", true)
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RequestPty("xterm", 24, 80, ssh.TerminalModes{}); err != nil {
		t.Fatal(err)
	}
	var terminal bytes.Buffer
	s.Stdout = &terminal
	s.Stdin = strings.NewReader("cd site\rpwd\rwrite greeting hello\rexit\r")
	if err := s.Shell(); err != nil {
		t.Fatal(err)
	}
	if err := s.Wait(); err != nil || !strings.Contains(terminal.String(), "capybara:/site> pwd\r\n/site\r\n") {
		t.Fatalf("shell: %q, %v", terminal.String(), err)
	}
	m.expect("cat site/greeting", "hello\n")
	if out := run("pwd", true); out != "/\n" {
		t.Fatal("shared directory", out)
	}
	run("volume create state 16", true)
	m.expect("ls .volumes", "disk   16777216  state\n")
	m.send("cd .volumes")
	m.until("capybara:/.volumes> ")
	m.ask("capybara:/.volumes> ", "ls state", "disk   16777216  state")
	m.send("cd ..")
	m.until(prompt)
	t.Log("transferring ordinary files")
	transferSSH(t, c)
	t.Run("OpenSSH", func(t *testing.T) { openSSH(t, port, hostKey) })
	t.Log("running an image and forwarding a local port")
	if got := run("timmy run "+hub.at+"box cat /etc/motd", true); !strings.Contains(got, "second") {
		t.Fatal(got)
	}
	failure, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	output, err := failure.CombinedOutput("timmy run " + hub.at + "box sh -c 'exit 7'")
	if result, ok := err.(*ssh.ExitError); !ok || result.ExitStatus() != 7 {
		t.Fatalf("status %v with output %q", err, output)
	}
	failure.Close()
	if got := run("timmy run -d --name echo -p 127.0.0.1:8080:8888 "+hub.at+"echo", true); !strings.Contains(got, "Detached process") {
		t.Fatal(got)
	}
	waitCommand(t, m, "log echo", "echo service ready")
	// A host forward to a loopback-only publication must not yield data.
	if plain, err := net.DialTimeout("tcp4", fmt.Sprint("127.0.0.1:", closed), time.Second); err == nil {
		plain.SetReadDeadline(time.Now().Add(time.Second))
		if n, _ := plain.Read(make([]byte, 1)); n != 0 {
			t.Fatal("loopback service exposed")
		}
		plain.Close()
	}
	for _, addr := range []string{"10.0.2.2:80", "127.0.0.1:8443", "127.0.0.1:8888"} {
		if tunnel, err := c.Dial("tcp", addr); err == nil {
			tunnel.Close()
			t.Fatalf("tunnel to %s", addr)
		}
	}
	tunnel, err := c.Dial("tcp", "127.0.0.1:8080")
	if err != nil {
		t.Fatal("opening tunnel", err)
	}
	b, err := io.ReadAll(tunnel)
	tunnel.Close()
	if err != nil || string(b) != "tcp reply\n" {
		t.Fatalf("tunnel: %q %v", b, err)
	}
	if got := run("timmy exec echo cat /etc/motd", true); !strings.Contains(got, "second") {
		t.Fatal(got)
	}
	admin := newRemote(t, api)
	admin.login(https)
	if out, err := admin.try("", "", "disks"); err != nil || !strings.Contains(out, "  /  ") || !strings.Contains(out, "UUID") {
		t.Fatalf("disks: %q %v", out, err)
	}
	if out, err := admin.try("", "", "timmy", "exec", "echo", "sh", "-c", "echo 'through capy'"); err != nil || !strings.Contains(out, "through capy") {
		t.Fatalf("exec: %q %v", out, err)
	}
	run("kill echo", true)
	waitClosed := func(client *ssh.Client, action string) {
		t.Helper()
		disconnected := make(chan error, 1)
		go func() { disconnected <- client.Wait() }()
		select {
		case <-disconnected:
		case <-time.After(8 * time.Second):
			t.Fatalf("%s left the SSH connection alive", action)
		}
	}
	m.send("ssh off")
	m.until("ssh off\n" + off + prompt)
	waitClosed(c, "ssh off")
	if out, err := admin.try("", "", "run", "pwd"); err != nil || out != "/\n" {
		t.Fatalf("api after ssh off: %v %q", err, out)
	}
	m.ask(prompt, "ssh on", "SSH and SFTP")
	if fingerprint() != print {
		t.Fatal("host key changed")
	}
	// Even an off/on pair between two listener polls must drop an
	// existing SFTP session and leave the new listener usable.
	previous, err := dial("capy", secret)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	idle, err := sftp.NewClient(previous)
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	m.expect("ssh off", off)
	m.ask(prompt, "ssh on", "SSH and SFTP")
	waitClosed(previous, "ssh off followed by ssh on")
	if fingerprint() != print {
		t.Fatal("host key changed after rapid restart")
	}
	next, err := dial("capy", secret)
	if err != nil {
		t.Fatal(err)
	}
	next.Close()
	m.stop()
	m = boot(t, diskArgs(path)...)
	m.until(prompt)
	if fingerprint() != print {
		t.Fatal("host key changed after reboot")
	}
	again, err := dial("capy", secret)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	m.ask(prompt, "api off", "The management service is off")
	waitClosed(again, "api off")
	m.expect("ssh", "SSH and SFTP are enabled. Start management with api on.\n")
	m.stop()
}

func transferSSH(t *testing.T, c *ssh.Client) {
	t.Helper()
	fs, err := sftp.NewClient(c)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := fs.Getwd()
	check(err)
	if dir != "/" {
		t.Fatal(dir)
	}
	root, err := fs.ReadDir(dir)
	check(err)
	dirs := make(map[string]bool)
	for _, entry := range root {
		if entry.Name() == "password" || entry.Name() == "ssh.key" || entry.Name() == "api.key" {
			t.Fatalf("SFTP listed %s", entry.Name())
		}
		dirs[entry.Name()] = entry.IsDir()
	}
	if !dirs["site"] || !dirs["mnt"] || !dirs[".volumes"] {
		t.Fatalf("missing root entries: %v", dirs)
	}
	list, err := fs.ReadDir("/mnt/by-uuid")
	check(err)
	if len(list) != 1 || !list[0].IsDir() {
		t.Fatal(list)
	}
	alias := "/mnt/by-uuid/" + list[0].Name()
	volumes, err := fs.ReadDir(alias + "/.volumes")
	check(err)
	if len(volumes) != 1 || volumes[0].Name() != "state" || volumes[0].Size() != 16<<20 || volumes[0].Mode()&os.ModeDevice == 0 {
		t.Fatalf("volume listing: %v", volumes)
	}
	if err := fs.Remove(".volumes/state"); err == nil {
		t.Fatal("removed a disk as a file")
	}
	if err := fs.PosixRename("site/greeting", ".volumes/state"); err == nil {
		t.Fatal("replaced a disk with a file")
	}
	if _, err := fs.Open(".volumes/state"); err == nil {
		t.Fatal("read raw blocks through SFTP")
	}
	if _, err := fs.Create(".volumes/state"); err == nil {
		t.Fatal("truncated a disk through SFTP")
	}
	stat, err := fs.Stat(".volumes/state")
	check(err)
	if stat.Size() != 16<<20 {
		t.Fatal("disk changed")
	}
	for _, name := range []string{"api.key", "password", "/site/../ssh.key", alias + "/ssh.key", "/mnt/main/ssh.key", "/mnt/missing/file"} {
		if _, err := fs.Open(name); err == nil {
			t.Fatalf("read %s", name)
		}
		if _, err := fs.Create(name); err == nil {
			t.Fatalf("created %s", name)
		}
	}
	space, err := fs.StatVFS(dir)
	check(err)
	if space.Bavail == 0 || space.Bavail > space.Blocks {
		t.Fatal(space)
	}
	check(fs.Mkdir("site/assets"))
	const file = "site/assets/file"
	want := bytes.Repeat([]byte{0, 1, 2, 10, 13, 255, 0}, 20371)
	f, err := fs.Create(file)
	check(err)
	n, err := f.Write(want)
	check(err)
	if n != len(want) {
		t.Fatal(n)
	}
	check(f.Close())
	if _, err := fs.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL); err == nil {
		t.Fatal("recreated file")
	}
	f, err = fs.OpenFile(file, os.O_WRONLY|os.O_APPEND)
	check(err)
	_, err = f.Write([]byte("end"))
	check(err)
	check(f.Close())
	check(fs.Rename(file, file+".bin"))
	check(fs.Chmod(file+".bin", 0600))
	when := time.Unix(1723000000, 0)
	check(fs.Chtimes(file+".bin", when, when))
	f, err = fs.Open(alias + "/" + file + ".bin")
	check(err)
	stat, err = f.Stat()
	check(err)
	if stat.Mode().Perm() != 0600 || !stat.ModTime().Equal(when) {
		t.Fatalf("metadata %v %v", stat.Mode(), stat.ModTime())
	}
	data, err := io.ReadAll(f)
	check(err)
	check(f.Close())
	if !bytes.Equal(data, append(want, "end"...)) {
		t.Fatalf("read %d bytes", len(data))
	}
	temp := file + ".tmp"
	f, err = fs.Create(temp)
	check(err)
	_, err = f.Write(want)
	check(err)
	check(f.Close())
	check(fs.Chmod(temp, 0640))
	if err := fs.Rename(temp, file+".bin"); err == nil {
		t.Fatal("plain SFTP rename replaced an existing file")
	}
	check(fs.PosixRename(temp, alias+"/"+file+".bin"))
	if _, err := fs.Stat(temp); !os.IsNotExist(err) {
		t.Fatal("temporary file survived", err)
	}
	stat, err = fs.Stat(file + ".bin")
	check(err)
	if stat.Mode().Perm() != 0640 || stat.Size() != int64(len(want)) {
		t.Fatalf("replaced file: %v", stat)
	}
	f, err = fs.Open(file + ".bin")
	check(err)
	data, err = io.ReadAll(f)
	check(err)
	check(f.Close())
	if !bytes.Equal(data, want) {
		t.Fatal("SFTP rename changed the data")
	}
	if err := fs.PosixRename(file+".bin", alias+"/ssh.key"); err == nil {
		t.Fatal("replaced a protected management key")
	}
	check(fs.Truncate(file+".bin", 7))
	if err := fs.RemoveDirectory("site/assets"); err == nil {
		t.Fatal("removed nonempty directory")
	}
	check(fs.Remove(file + ".bin"))
	check(fs.RemoveDirectory("site/assets"))
}

// Exercise a second SSH implementation when the host has the OpenSSH
// command-line clients. Pin the key already checked on the serial console.
// Use separate credentials and known hosts from the developer's account.
func openSSH(t *testing.T, port int, key ssh.PublicKey) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the temporary password prompt requires a POSIX shell")
	}
	for _, tool := range []string{"ssh", "sftp"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	dir := t.TempDir()
	save := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	ask := save("ask", []byte("#!/bin/sh\nprintf '%s\\n' \"$TEST_PASSWORD\"\n"))
	hosts := save("hosts", fmt.Appendf(nil, "[127.0.0.1]:%d %s", port, ssh.MarshalAuthorizedKey(key)))
	run := func(tool, input string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		flags := []string{"-F", "/dev/null", "-oPort=" + strconv.Itoa(port),
			"-oUserKnownHostsFile=" + hosts, "-oGlobalKnownHostsFile=/dev/null", "-oStrictHostKeyChecking=yes",
			"-oPreferredAuthentications=password", "-oNumberOfPasswordPrompts=1", "-oConnectTimeout=10"}
		cmd := exec.CommandContext(ctx, tool, append(flags, args...)...)
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader(input)
		cmd.Env = []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH"), "DISPLAY=test",
			"SSH_ASKPASS_REQUIRE=force", "SSH_ASKPASS=" + ask, "TEST_PASSWORD=" + secret}
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", tool, err, b)
		}
		return strings.ReplaceAll(string(b), "\r", "")
	}
	if got := run("ssh", "", "-T", "capy@127.0.0.1", "pwd"); !strings.Contains(got, "/\n") {
		t.Fatal(got)
	}
	data := bytes.Repeat([]byte("file from OpenSSH\x00\n"), 6000)
	save("source", data)
	save("previous", []byte("previous"))
	out := run("sftp", "pwd\nput previous uploaded\nput source work\nrename work uploaded\nget uploaded copy\nrm uploaded\nbye\n", "capy@127.0.0.1")
	got, err := os.ReadFile(filepath.Join(dir, "copy"))
	if err != nil || !bytes.Equal(got, data) || !strings.Contains(out, "Remote working directory: /\n") {
		t.Fatalf("sftp round trip: %v: %s", err, out)
	}
}
