//go:build integration

package test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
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
	port, published, closed := freePort(t), freePort(t), freePort(t)
	flags := fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22,hostfwd=tcp:127.0.0.1:%d-:8443,hostfwd=tcp:127.0.0.1:%d-:8080", port, published, closed)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", flags, 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	const off = "SSH and SFTP are off. Start them with ssh on.\n"
	m.expect("ssh", off)
	m.expect("guests --json", "[]\n")
	m.ask(prompt, "machine --json", "\"memory_free_bytes\"")
	m.expect("ssh on", "The machine has no password yet. Choose one with the command password.\n")
	if findPrint(m.choose(secret)) == "" {
		t.Fatal("no SSH fingerprint after setting password")
	}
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
	// QEMU's port forward completes the local TCP handshake even with
	// no listener. Prove the port is free by publishing a workload there.
	runPort := fmt.Sprint("127.0.0.1:", published)
	for _, test := range [][2]string{{"root", "wrong"}, {"capy", secret}} {
		if c, err := dial(test[0], test[1]); err == nil {
			c.Close()
			t.Fatal("accepted an invalid login")
		}
	}
	c, err := dial("root", secret)
	if err != nil {
		m.send("log sshd")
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
	run("cat etc/ssh/key", false)
	run("cat /mnt/main/etc/ssh/key", false)
	run("write mine x", true)
	run("mv mine etc/ssh/mine", false)
	run("rm mine", true)
	run("cat etc/password", false)
	run("write etc/password wrong", false)
	run("rm etc/ssh/mode", false)
	run("password", false)
	run("attach sshd", false)
	run("attach 1", false)
	run("ping", false)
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
	// These are recovery commands even on cards that open Zsh by default.
	if err := s.Start("console"); err != nil {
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
	for _, cmd := range []string{"machine", "guests", "disk", "volume", "update"} {
		result := run(cmd+" --json", true)
		if !json.Valid([]byte(result)) || cmd == "guests" && result != "[]\n" {
			t.Fatalf("%s: %s", cmd, result)
		}
	}
	run("write demo.vm run=busybox env=TOKEN=redacted mount=state:/data", true)
	if got := run("guests --json", true); strings.Contains(got, "redacted") || !strings.Contains(got, "\"name\":\"demo\"") || !strings.Contains(got, "\"state\":\"off\"") {
		t.Fatal(got)
	}
	if got := run("volume --json", true); !strings.Contains(got, "\"needed_by\":[\"demo\"]") {
		t.Fatal(got)
	}
	m.ask(prompt, "guests", "demo")
	m.ask(prompt, "guests --json", "\"disks\":[\"state\"]")
	m.ask(prompt, "volume --json", "\"needed_by\":[\"demo\"]")
	removeSettings := func(path string) {
		t.Helper()
		h := &sshHost{t: t, Client: c}
		if out, err := h.command("console", "rm "+path+"\nexit\n"); err != nil || out != "" {
			t.Fatalf("remove %s: %s, %v", path, out, err)
		}
	}
	removeSettings("demo.vm")
	m.expect("ls .volumes", "disk   16777216  state\n")
	m.send("cd .volumes")
	m.until("capybara:/.volumes> ")
	m.ask("capybara:/.volumes> ", "ls state", "disk   16777216  state")
	m.send("cd ..")
	m.until(prompt)
	t.Log("transferring ordinary files")
	transferSSH(t, c)
	t.Run("PublicKey", func(t *testing.T) { keySSH(t, c, port, hostKey, m.bootedZsh) })
	t.Run("GuestFiles", func(t *testing.T) { guestFilesSSH(t, c, m.rootAlias()) })
	run("write private.vm run=busybox", true)
	for _, root := range []string{"", m.rootAlias()} {
		for _, path := range []string{"/.ssh", "/update", "/private.vm"} {
			out := run("timmy run -d -v "+root+path+":/host "+hub.at+"box", false)
			if !strings.Contains(out, "bind source") {
				t.Fatalf("%s: %s", root+path, out)
			}
		}
	}
	removeSettings("private.vm")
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
	if got := run("timmy run -d --name echo -p 127.0.0.1:8080:8888 -p 8443:8888 "+hub.at+"echo", true); !strings.Contains(got, "Detached process") {
		t.Fatal(got)
	}
	waitCommand(t, m, "log echo", "echo service ready")
	conn, err := net.DialTimeout("tcp4", runPort, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	data, err := io.ReadAll(conn)
	conn.Close()
	if err != nil || string(data) != "tcp reply\n" {
		t.Fatalf("workload on port 8443: %q %v", data, err)
	}
	// A host forward to a loopback-only publication must not yield data.
	if plain, err := net.DialTimeout("tcp4", fmt.Sprint("127.0.0.1:", closed), time.Second); err == nil {
		plain.SetReadDeadline(time.Now().Add(time.Second))
		if n, _ := plain.Read(make([]byte, 1)); n != 0 {
			t.Fatal("loopback service exposed")
		}
		plain.Close()
	}
	for _, addr := range []string{"10.0.2.2:80", "127.0.0.1:8444", "127.0.0.1:8888"} {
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
	if out := run("timmy exec echo sh -c \"echo 'through ssh'\"", true); !strings.Contains(out, "through ssh") {
		t.Fatal(out)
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
	m.expect("ssh", off)
	m.ask(prompt, "ssh on", "SSH and SFTP")
	if fingerprint() != print {
		t.Fatal("host key changed")
	}
	// Even an immediate off/on pair must drop an
	// existing SFTP session and leave the new listener usable.
	previous, err := dial("root", secret)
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
	next, err := dial("root", secret)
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
	again, err := dial("root", secret)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	m.expect("ssh off", off)
	waitClosed(again, "ssh off")
	m.stop()
	m = boot(t, diskArgs(path)...)
	m.until(prompt)
	m.expect("ssh", off)
	m.stop()
}

// The old release allowed applications to use both paths as ordinary
// files. Password access remains available for an administrator to review
// them, without automatically trusting a key or installing a package.
func TestSSHUpgrade(t *testing.T) {
	if os.Getenv("NETWORK") != "on" {
		t.Skip("needs SSH")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path)
	port := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22", port), 1))
	start := func() *machine {
		m := boot(t, diskArgs(path)...)
		m.until(prompt)
		return m
	}
	m := start()
	h := newHost(t, port)
	h.login(findPrint(m.choose(secret)))
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	allowed := func(want bool) {
		t.Helper()
		c, err := ssh.Dial("tcp4", h.address, &ssh.ClientConfig{
			User: "root", Auth: []ssh.AuthMethod{ssh.PublicKeys(key)},
			HostKeyCallback: func(_ string, _ net.Addr, host ssh.PublicKey) error {
				if ssh.FingerprintSHA256(host) != h.fingerprint {
					return fmt.Errorf("host key changed")
				}
				return nil
			},
		})
		if err == nil {
			c.Close()
		}
		if (err == nil) != want || err != nil && !strings.Contains(err.Error(), "unable to authenticate") {
			t.Fatalf("key access, want %v: %v", want, err)
		}
	}
	h.run("mkdir /.ssh")
	h.put("/.ssh/authorized_keys", bytes.NewReader(ssh.MarshalAuthorizedKey(key.PublicKey())))
	h.put(stagedName, strings.NewReader("an ordinary file"))
	h.disconnect()
	m.expect("touch api.on", "")
	m.expect("rm etc/ssh/mode", "")
	m.stop()
	m = start()
	h.login(m.print())
	allowed(false)
	if out, err := h.command("reboot", ""); err == nil || !strings.Contains(out, "pre-existing") {
		t.Fatalf("used unreviewed package: %v %s", err, out)
	}
	if out := h.run("cat " + stagedName); out != "an ordinary file\n" {
		t.Fatal(out)
	}
	h.run("rm " + stagedName)
	h.run("ssh on")
	allowed(true)
	h.disconnect()
	const off = "SSH and SFTP are off. Start them with ssh on.\n"
	m.expect("ssh off", off)
	m.stop()
	m = start()
	m.expect("ssh", off) // an old api.on must not override ssh off
	m.stop()
}

func keySSH(t *testing.T, c *ssh.Client, port int, hostKey ssh.PublicKey, overview bool) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	dial := func(user string, ok bool) {
		t.Helper()
		client, err := ssh.Dial("tcp4", fmt.Sprint("127.0.0.1:", port), &ssh.ClientConfig{
			User: user, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
			HostKeyCallback: ssh.FixedHostKey(hostKey),
		})
		if err == nil {
			client.Close()
		}
		if (err == nil) != ok {
			t.Fatalf("login as %s: %v, wanted success=%v", user, err, ok)
		}
	}
	fs, err := sftp.NewClient(c)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Close()
	if err := fs.Mkdir("/.ssh"); err != nil {
		t.Fatal(err)
	}
	dial("root", false)
	const path = "/.ssh/authorized_keys"
	key := ssh.MarshalAuthorizedKey(signer.PublicKey())
	save := func(prefix string) {
		t.Helper()
		f, err := fs.Create(path + ".tmp")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(append([]byte(prefix), key...)); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if err := fs.PosixRename(path+".tmp", path); err != nil {
			t.Fatal(err)
		}
	}
	save("command=\"pwd\" ")
	dial("root", false)
	dial("console", false)
	save("# one administrator\n\n")
	dial("capy", false)
	dial("root", true)
	dial("console", overview)
	if err := fs.Remove(path); err != nil {
		t.Fatal(err)
	}
	dial("root", false)
	dial("console", false)
}

// Both a direct write and the common upload-then-rename pattern must
// leave valid guest files intact when the new settings are incomplete.
func guestFilesSSH(t *testing.T, c *ssh.Client, alias string) {
	h := &sshHost{t: t, Client: c}
	fs := h.transfer()
	defer fs.Close()
	const original = "guest=mola memory=300"
	const replacement = "guest=mola memory=400\n"
	const path = "/shop.vm"
	h.put(path, strings.NewReader(original))
	check := func(want string) {
		t.Helper()
		got, err := h.command("console", "cat "+path+"\nexit\n")
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(got) != strings.TrimSpace(want) {
			t.Fatalf("settings changed to %q, wanted %q", got, want)
		}
	}
	for _, name := range []string{path, alias + path, "/123.vm", "/sshd.vm"} {
		f, err := fs.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		s := "unknown=setting"
		if name == "/123.vm" || name == "/sshd.vm" {
			s = original
		}
		if _, err := io.WriteString(f, s); err != nil {
			t.Fatal(err)
		}
		check(original)
		if err := f.Close(); err == nil {
			t.Fatal("accepted invalid guest", name)
		}
		check(original)
	}
	h.put("/new", strings.NewReader("memory=-1"))
	if err := fs.PosixRename("/new", alias+path); err == nil {
		t.Fatal("replaced guest with invalid settings")
	}
	if err := fs.Rename("/new", "/another.vm"); err == nil {
		t.Fatal("renamed invalid guest settings")
	}
	if err := fs.Remove("/new"); err != nil {
		t.Fatal(err)
	}
	if err := fs.Truncate(path, 0); err == nil {
		t.Fatal("truncated guest settings")
	}
	f, err := fs.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(f, strings.Repeat(" ", 1025)); err == nil {
		t.Fatal("accepted oversized settings")
	}
	f.Close()
	check(original)
	// The client disconnects before CLOSE, even though all bytes arrived.
	dropped := h.transfer()
	f, err = dropped.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(f, replacement); err != nil {
		t.Fatal(err)
	}
	dropped.Close()
	check(original)
	f, err = fs.Create(alias + path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(f, replacement); err != nil {
		t.Fatal(err)
	}
	check(original)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	check(replacement)
	if err := fs.Remove(path); err != nil {
		t.Fatal(err)
	}
	// The suffix has no special meaning below the top level.
	h.put("/site/foo.vm", strings.NewReader("arbitrary"))
	if err := fs.Remove("/site/foo.vm"); err != nil {
		t.Fatal(err)
	}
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
		if entry.Name() == "etc" || entry.Name() == "api.key" {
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
	for _, name := range []string{"api.key", "/etc/password", "/site/../etc/ssh/key", alias + "/etc/ssh/key", "/mnt/main/etc/ssh/key", alias + "/etc", "/mnt/missing/file"} {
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
	if err := fs.PosixRename(file+".bin", alias+"/etc/ssh/key"); err == nil {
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
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	identity := save("identity", pem.EncodeToMemory(block))
	save("public", ssh.MarshalAuthorizedKey(signer.PublicKey()))
	ask := save("ask", []byte("#!/bin/sh\nprintf '%s\\n' \"$TEST_PASSWORD\"\n"))
	hosts := save("hosts", fmt.Appendf(nil, "[127.0.0.1]:%d %s", port, ssh.MarshalAuthorizedKey(key)))
	run := func(tool, input string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		flags := []string{"-F", "/dev/null", "-oPort=" + strconv.Itoa(port),
			"-oUserKnownHostsFile=" + hosts, "-oGlobalKnownHostsFile=/dev/null", "-oStrictHostKeyChecking=yes",
			"-oIdentityAgent=none", "-oIdentitiesOnly=yes", "-oIdentityFile=" + identity,
			"-oPreferredAuthentications=publickey,password", "-oNumberOfPasswordPrompts=1", "-oConnectTimeout=10"}
		cmd := exec.CommandContext(ctx, tool, append(flags, args...)...)
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader(input)
		cmd.Env = []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH"), "DISPLAY=test",
			"SSH_ASKPASS_REQUIRE=force", "SSH_ASKPASS=" + ask, "TEST_PASSWORD=" + secret}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		b, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v: %s", tool, err, stderr.Bytes())
		}
		return string(b)
	}
	if got := run("ssh", "", "-T", "root@127.0.0.1", "pwd"); !strings.Contains(got, "/\n") {
		t.Fatal(got)
	}
	data := bytes.Repeat([]byte("file from OpenSSH\x00\n"), 6000)
	save("source", data)
	save("previous", []byte("previous"))
	out := run("sftp", "pwd\nput previous uploaded\nput source work\nrename work uploaded\nget uploaded copy\nrm uploaded\n-mkdir /.ssh\nput public /.ssh/authorized_keys\nbye\n", "root@127.0.0.1")
	got, err := os.ReadFile(filepath.Join(dir, "copy"))
	if err != nil || !bytes.Equal(got, data) || !strings.Contains(out, "Remote working directory: /\n") {
		t.Fatalf("sftp round trip: %v: %s", err, out)
	}
	// Batch mode forbids the password prompt. The new public key must
	// work, and SSH must preserve every binary byte in both directions.
	batch := func(input, command string) string {
		t.Helper()
		return run("ssh", input, "-oBatchMode=yes", "-T", "root@127.0.0.1", command)
	}
	binary := string(data) + "\r\n\x00\xff"
	if got := batch(binary, fmt.Sprint("image import openssh ", len(binary))); got != "" {
		t.Fatalf("import: %q", got)
	}
	if got := batch("", "volume export openssh"); got != binary {
		t.Fatalf("OpenSSH changed the binary stream: got %d bytes, want %d", len(got), len(binary))
	}
	batch("", "volume rm openssh")
	if out := batch("rm /.ssh/authorized_keys\nexit\n", "console"); out != "" {
		t.Fatal(out)
	}
}
