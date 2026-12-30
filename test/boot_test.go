//go:build integration

// These tests use the real kernel and disposable raw disks. Run with make test.
package test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	prompt    = "capybara:/> "
	zshPrompt = "root@capybara:/# "

	// The questions of a machine that has no password. See until.
	question = "New password, or Enter to do this later: "
	which    = "Its number, or Enter for US: "
)

type machine struct {
	t   *testing.T
	cmd *exec.Cmd
	out *bufio.Reader
	in  io.WriteCloser

	marks     int // see attach
	banner    string
	crashes   bool   // on purpose
	asks      bool   // until does not answer the questions
	early     string // see appears
	bootedZsh bool   // first console on a card with host tools
}

func boot(t *testing.T, opts ...string) *machine {
	t.Helper()
	timeout := 90 * time.Second
	if os.Getenv("TEST_BENCH") != "" || os.Getenv("TEST_ARCH") == "amd64" {
		timeout = 4 * time.Minute // QEMU emulates that CPU, which translates Mola's programs
	}
	if d, err := time.ParseDuration(os.Getenv("TEST_TIMEOUT")); err == nil {
		timeout = d
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	t.Cleanup(cancel)
	args := strings.Fields(os.Getenv("QEMUFLAGS"))
	if path := os.Getenv("TEST_PCAP"); path != "" {
		args = append(args, "-object", "filter-dump,id=dump0,netdev=net0,file="+path)
	}
	cmd := exec.CommandContext(ctx, os.Getenv("QEMU"), append(args, opts...)...)
	cmd.Dir = ".."
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	return &machine{t: t, cmd: cmd, out: bufio.NewReader(out), in: in, asks: os.Getenv("TEST_ASKS") != ""}
}

// until reads up to a text. On the way it puts off the choice of a password, which
// a machine with a new disk asks for before it gives the console to others.
func (m *machine) until(end string) string {
	m.t.Helper()
	var out []byte
	answered := false
	// A machine that says nothing for this long hangs. Give a test that
	// waits for it an answer before its deadline.
	quiet := 60 * time.Second
	if os.Getenv("TEST_BENCH") != "" || os.Getenv("TEST_BOARD") != "" || os.Getenv("TEST_ARCH") == "amd64" {
		// An emulated board takes long to read a guest's image from its card,
		// and an emulated CPU for a loop in a guest.
		quiet = 2 * time.Minute
	}
	if os.Getenv("TEST_LONG") != "" {
		quiet = 6 * time.Minute // an update may take five to give up
	}
	stall := time.AfterFunc(quiet, func() { m.cmd.Process.Kill() })
	defer stall.Stop()
	for len(out) < 256<<10 {
		c, err := m.out.ReadByte()
		stall.Reset(quiet)
		if err != nil {
			m.t.Fatalf("waiting for %q: %v\n%s", end, err, out)
		}
		if c == '\r' {
			continue
		}
		out = append(out, c)
		// Bash turns bracketed paste on and off around every prompt.
		if c == 'h' || c == 'l' {
			out = bytes.TrimSuffix(out, []byte("\x1b[?2004"+string(c)))
		}
		if len(out) >= len(end) && string(out[len(out)-len(end):]) == end {
			if answered {
				m.early = string(out)
			}
			return string(out)
		}
		// These management tests need the recovery console. Ctrl-] works
		// both before and after an upgrade to the HDMI overview.
		if c == ' ' && end == prompt && !m.bootedZsh && bytes.HasSuffix(out, []byte(zshPrompt)) && os.Getenv("TEST_HOST_SHELL") != "" {
			m.bootedZsh = true
			m.key(stopKey)
		}
		if c == ' ' && !m.asks && (bytes.HasSuffix(out, []byte(question)) || bytes.HasSuffix(out, []byte(which))) {
			m.send("")
			answered = true
		}
		if c == '\n' && !m.crashes {
			line := out[bytes.LastIndexByte(out[:len(out)-1], '\n')+1:]
			if bytes.HasPrefix(line, []byte("Kernel panic: ")) || bytes.HasPrefix(line, []byte("Kernel exception ")) ||
				bytes.HasPrefix(line, []byte("The kernel stopped without a message.")) {
				m.t.Fatalf("waiting for %q: the kernel crashed\n%s", end, out)
			}
		}
	}
	m.t.Fatalf("excess output waiting for %q", end)
	return ""
}

func (m *machine) send(command string) {
	m.t.Helper()
	m.early = ""
	if command == "reboot" {
		m.bootedZsh = false // it may start again, see until
	}
	if _, err := fmt.Fprintln(m.in, command); err != nil {
		m.t.Fatal(err)
	}
}

// Management tests start in recovery. Cards with host tools run the two
// bundled launchers in Zsh. Other images use the original console.
func (m *machine) guestShell() string {
	m.t.Helper()
	if !m.bootedZsh {
		return prompt
	}
	m.send("zsh")
	m.until(zshPrompt)
	return zshPrompt
}

func (m *machine) leaveGuestShell() {
	m.t.Helper()
	if m.bootedZsh {
		m.key(stopKey)
		m.until(prompt)
	}
}

func (m *machine) guestStatus(status int) string {
	m.t.Helper()
	if m.bootedZsh {
		out := m.until(zshPrompt)
		m.ask(zshPrompt, "echo status=$?", fmt.Sprintf("\nstatus=%d\n", status))
		return out
	}
	out := m.until(prompt)
	if !strings.Contains(out, fmt.Sprintf("Roomette exited with status %d\n", status)) {
		m.t.Fatal(out)
	}
	return out
}

func (m *machine) expect(command, result string) {
	m.t.Helper()
	m.send(command)
	if got := m.until(prompt); got != command+"\n"+result+prompt {
		m.t.Fatalf("command %q returned %q, expected %q", command, got, result)
	}
}

// drives checks lines in the list of the drives.
func (m *machine) drives(want ...string) {
	m.t.Helper()
	m.send("disk")
	got := m.until(prompt)
	for _, line := range want {
		if !strings.Contains(got, "\n"+line+"\n") {
			m.t.Fatalf("no %q in %q", line, got)
		}
	}
}

// On an image for a board the main disk receives its UUID at first boot.
func (m *machine) rootAlias() string {
	m.t.Helper()
	m.send("disk")
	got := m.until(prompt)
	_, line, ok := strings.Cut(got, "\n  /  UUID ")
	id, _, _ := strings.Cut(line, "\n")
	if !ok || len(id) != 36 {
		m.t.Fatalf("missing main disk or UUID in %q", got)
	}
	return "/mnt/by-uuid/" + id
}

func (m *machine) stop() {
	m.t.Helper()
	m.send("poweroff")
	m.until("Powering off.\n")
	if err := m.cmd.Wait(); err != nil {
		m.t.Fatal(err)
	}
}

func image(t *testing.T, args ...string) string {
	t.Helper()
	if os.Getenv("TEST_BOARD") != "" && args[0] == "create" {
		// A card has the boot files first. QEMU wants a power of two.
		card(t, "base", args[1])
		size := "1024"
		if len(args) == 3 {
			size = "32768"
		}
		args = []string{"grow", args[1], size}
	}
	return diskTool(t, args...)
}

// Use the disk tool directly for private application volumes. Only the
// outer disk gets a firmware partition and SD card geometry on a board.
func diskTool(t *testing.T, args ...string) string {
	t.Helper()
	data, err := exec.Command(os.Getenv("DISK_TOOL"), args...).CombinedOutput()
	if err != nil {
		t.Fatalf("disk %v: %v, %s", args, err, data)
	}
	return string(data)
}

func checkKernel(t *testing.T, banner string) {
	t.Helper()
	arch := os.Getenv("TEST_ARCH")
	if (arch != "amd64" && arch != "arm64") || !strings.Contains(banner, "Capybara OS  /  "+arch+"\n") {
		t.Fatalf("expected Capybara OS on %q, got %q", arch, banner)
	}
}

func onNVMe() bool { return strings.HasPrefix(os.Getenv("TEST_DISK"), "nvme") }
func onSATA() bool { return os.Getenv("TEST_DISK") == "ide-hd" }

// strangeDisk is what the kernel says of a main disk that is not Capybara's.
func strangeDisk() string {
	switch {
	case onNVMe():
		return "the NVMe drive is not Capybara's and stays as it is, see disk"
	case onSATA():
		return "no disk is Capybara's, see disk"
	}
	return "no valid filesystem"
}

func diskArgs(path string) []string {
	if os.Getenv("TEST_BOARD") != "" {
		if onNVMe() {
			return slotDrive(path, "")
		}
		if os.Getenv("TEST_DISK") == "usb" {
			return usbStick(path)
		}
		return []string{"-drive", "if=sd,format=raw,file=" + path}
	}
	device := os.Getenv("TEST_DISK")
	if device == "" {
		device = "virtio-blk-device"
	}
	return []string{"-drive", "if=none,id=d0,format=raw,file=" + path, "-device", device + ",drive=d0"}
}

func withDisk(t *testing.T, path string) *machine {
	t.Helper()
	m := boot(t, diskArgs(path)...)
	banner := m.until(prompt)
	checkKernel(t, banner)
	if !strings.Contains(banner, "WFS2 mounted") {
		t.Fatal(banner)
	}
	m.banner = banner
	return m
}

func TestCRUD(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.img")
	image(t, "create", path)
	m := withDisk(t, path)
	m.expect("ls", "dir  mnt/\n")
	m.expect("touch note", "")
	m.expect("ls", "dir  mnt/\n0  note\n")
	m.expect("write note hello", "")
	m.expect("append note  Go", "")
	m.expect("cat note", "hello Go\n")
	m.expect("mv note hello.txt", "")
	m.expect("cat note", "error: file not found\n")
	m.expect("write hello.txt updated", "")
	line := strings.Repeat("aBc1", 200)
	m.expect("write big "+line, "")
	m.expect("append big "+line, "")
	m.expect("cat big", line+line+"\n")
	m.send("reboot")
	if got := m.until(prompt); !strings.Contains(got, "WFS2 mounted") {
		t.Fatal(got)
	}
	m.expect("cat hello.txt", "updated\n")
	m.expect("cat big", line+line+"\n")
	m.expect("rm big", "")
	m.stop()

	if got := image(t, "cat", path, "hello.txt"); got != "updated" {
		t.Fatalf("host read %q", got)
	}
	if got := image(t, "check", path); got != "WFS2 OK, 1 files verified\n" {
		t.Fatal(got)
	}
	if os.Getenv("TEST_BOARD") != "" || onSATA() {
		return // QEMU has no cards or SATA disks with write protection
	}
	m = withDisk(t, path+",readonly=on")
	m.expect("cat big", "error: file not found\n")
	m.expect("cat hello.txt", "updated\n")
	refused := "error: filesystem is read-only\n"
	if onNVMe() {
		refused = "error: disk I/O failed\n" // QEMU does not announce the protection
	}
	m.expect("rm hello.txt", refused)
	m.expect("cat hello.txt", "updated\n")
	m.stop()
}

func TestDirectories(t *testing.T) {
	for name, size := range map[string][]string{"files only": nil, "with volumes": {"1024"}} {
		if os.Getenv("TEST_BOARD") != "" && size == nil {
			continue
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "data.img")
			image(t, append([]string{"create", path}, size...)...)
			long := strings.Repeat("0123456789abcdef", 4096)
			source := filepath.Join(t.TempDir(), "long")
			if err := os.WriteFile(source, []byte(long), 0600); err != nil {
				t.Fatal(err)
			}
			image(t, "put", path, source, "long")
			// Old disks could have ordinary files under mnt. The virtual
			// mount table hides those entries only at the host root.
			image(t, "mkdir", path, "mnt")
			image(t, "mkdir", path, "mnt/main")
			putFile(t, path, "mnt/main/old", "saved")
			m := withDisk(t, path)
			alias := m.rootAlias()
			m.expect("ls /mnt/by-uuid", filepath.Base(alias)+"/\n")
			m.expect("write /mnt/main/old lost", "error: no filesystem mounted\n")
			m.expect("cat "+alias+"/mnt/main/old", "saved\n")
			m.expect("touch empty", "")
			m.expect("write note before", "")
			m.expect("append note  and after", "")
			m.expect("mkdir etc", "")
			m.expect("mkdir etc/net", "")
			m.expect("write etc/net/dns 9.9.9.9", "")
			m.expect("mv note etc", "")
			m.expect("ls", "dir  mnt/\n0  empty\ndir  etc/\n65536  long\n")
			m.expect("ls etc", "dir  net/\n16  note\n")
			m.expect("rm etc", "error: directory not empty\n")
			m.expect("write etc text", "error: is a directory\n")
			m.expect("write none/x text", "error: file not found\n")
			m.expect("mv etc etc/net", "error: too deep, or a directory inside itself\n")
			m.send("reboot")
			if got := m.until(prompt); !strings.Contains(got, "WFS2 mounted") {
				t.Fatal(got)
			}
			m.expect("cat etc/note", "before and after\n")
			m.expect("cat etc/net/dns", "9.9.9.9\n")
			m.expect("append long !", "")
			m.expect("mv etc/net net", "")
			m.expect("pwd", "/\n")
			m.expect("ls /mnt", "by-uuid/\n")
			m.expect("ls /", "dir  mnt/\n0  empty\ndir  etc/\n65537  long\ndir  net/\n")
			m.expect("cat "+alias+"/etc/note", "before and after\n")
			m.expect("mv "+alias+"/mnt /recovered", "")
			m.expect("cat /recovered/main/old", "saved\n")
			m.send("cd etc")
			const here = "capybara:/etc> "
			m.until(here)
			m.ask(here, "pwd", "\n/etc\n")
			m.ask(here, "cat ../net/./dns", "\n9.9.9.9\n")
			m.send("cd")
			m.until(prompt)
			m.stop()
			if got := image(t, "cat", path, "long"); got != long+"!" {
				t.Fatal(len(got))
			}
			if got := image(t, "ls", path); !strings.Contains(got, "   dir  net/\n     7  net/dns\n") {
				t.Fatal(got)
			}
			if got := image(t, "check", path); got != "WFS2 OK, 5 files verified\n" {
				t.Fatal(got)
			}
		})
	}
}

// QEMU virt starts its RAM at the kernel base. On a small machine
// the allocator must not offer the rest of the first GiB as free RAM.
func TestSmallMemory(t *testing.T) {
	const loader = "loader,addr=0x41fff014,data="
	flags := os.Getenv("QEMUFLAGS")
	if os.Getenv("TEST_ARCH") != "arm64" || !strings.Contains(flags, loader) {
		t.Skip("requires the ARM64 direct loader")
	}
	args := strings.Fields(flags)
	for i, arg := range args {
		switch {
		case arg == "-m":
			args[i+1] = "192"
		case strings.HasPrefix(arg, loader):
			args[i] = loader + "192,data-len=4"
		}
	}
	t.Setenv("QEMUFLAGS", strings.Join(args, " "))
	m := boot(t)
	checkKernel(t, m.until(prompt))
	if free := m.free(); free < 96*1024 || free > (192-32)*1024 {
		t.Fatalf("192 MiB machine reported %d KiB free", free)
	}
	m.stop()
}

func TestNoDisk(t *testing.T) {
	m := boot(t)
	missing := "no VirtIO block device"
	if onNVMe() || onSATA() {
		missing = "no NVMe, SATA or SCSI disk"
	}
	if got := m.until(prompt); !strings.Contains(got, missing) {
		t.Fatal(got)
	}
	m.expect("ls", "error: no filesystem mounted\n")
	m.stop()
}

func TestUnknownDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unknown.img")
	if err := os.WriteFile(path, []byte("keep me"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, 8<<20); err != nil {
		t.Fatal(err)
	}
	m := boot(t, diskArgs(path)...)
	if got := m.until(prompt); !strings.Contains(got, strangeDisk()) {
		t.Fatal(got)
	}
	if onSATA() {
		m.appears("SATA disk sata: 8 MiB, QEMU HARDDISK, not Capybara's, see disk\n")
	}
	m.expect("write note text", "error: no filesystem mounted\n")
	m.stop()
	data, err := os.ReadFile(path)
	if err != nil || string(data[:7]) != "keep me" {
		t.Fatal("unrecognized disk modified", err)
	}
}

func TestLongFileAfterPowerLoss(t *testing.T) {
	path := filepath.Join(t.TempDir(), "max.img")
	image(t, "create", path)
	m := withDisk(t, path)
	line := strings.Repeat("0123456789", 100)
	for i := 0; i < 65; i++ {
		m.expect("append max "+line, "")
	}
	m.expect("append max "+line[:536], "")
	m.expect("append max "+line, "")
	m.expect("ls", "dir  mnt/\n66536  max\n")
	// Stop the emulator without a guest shutdown after the last prompt.
	if err := m.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	m.cmd.Wait()
	want := strings.Repeat(line, 65) + line[:536] + line
	if got := image(t, "cat", path, "max"); got != want {
		t.Fatal("lost committed data")
	}
	m = withDisk(t, path)
	m.expect("cat max", want[:65536]+"\n(the first 65536 of 66536 bytes)\n")
	m.stop()
}
