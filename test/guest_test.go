//go:build integration

package test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The full path is QEMU -> Wingman EL1 -> Go process EL0 -> Roomette Linux.
// Wait for replies at each prompt so the test exercises blocking console I/O.
func TestGuest(t *testing.T) {
	kind := os.Getenv("TEST_GUEST")
	if kind == "" {
		t.Skip("optional Linux boot, run task test:roomette or task test:debian")
	}
	path := filepath.Join(t.TempDir(), "wingman.img")
	image(t, "create", path)
	m := boot(t, "-drive", "if=none,id=d0,format=raw,file="+path, "-device", "virtio-blk-device,drive=d0")
	if kind == "hello" {
		log := m.until(prompt)
		if !strings.Contains(log, "hello from Linux ") || !strings.Contains(log, "aarch64\nRoomette exited with status 0") {
			t.Fatal(log)
		}
		m.stop()
		return
	}

	guestPrompt := "linux# "
	if kind == "debian" || kind == "wingman" {
		guestPrompt = "debian# "
	}
	banner := m.until(guestPrompt)
	if !strings.Contains(banner, "Wingman OS") || !strings.Contains(banner, "WFS1 mounted") ||
		!strings.Contains(banner, "Linux ") || !strings.Contains(banner, "aarch64") {
		t.Fatal(banner)
	}

	readShell := func() string {
		// Bash toggles bracketed paste around every prompt.
		out := m.until(guestPrompt)
		out = strings.ReplaceAll(out, "\x1b[?2004l", "")
		return strings.ReplaceAll(out, "\x1b[?2004h", "")
	}
	check := func(cmd, want string) {
		t.Helper()
		m.send(cmd)
		if got := readShell(); !strings.Contains(got, want) {
			t.Fatalf("%s returned %q, want %q", cmd, got, want)
		}
	}
	check("uname -srm", "aarch64")
	check("tty", "/dev/hvc0")
	check("echo abc >/tmp/file && cat /tmp/file", "\nabc\n")
	if kind == "debian" || kind == "wingman" {
		check("cat /etc/os-release", "Debian GNU/Linux")
		check("echo \"$BASH_VERSION\"", "release")
	}
	if os.Getenv("NETWORK") == "on" {
		checkGuestNetwork(t, kind, check)
	} else {
		check("test ! -d /sys/class/net/eth0 && echo offline", "\noffline\n")
	}
	if kind == "wingman" {
		check("pwd", "\n/workspace\n")
		check("command -v wingman", "\n/run/tools/wingman\n")
		check("bwrap --unshare-user --ro-bind / / -- /bin/echo sandbox-ready", "\nsandbox-ready\n")
		check("test -z \"$WINGMAN_TOKEN$WINGMAN_URL\" && echo unset", "\nunset\n")
		check("wingman --help", "wingman exec")
		if os.Getenv("NETWORK") == "on" {
			testGateway(t, check)
		}
	}
	m.send("date -u +%s")
	log := readShell()
	valid := false
	for _, line := range strings.Split(log, "\n") {
		if ts, err := strconv.ParseInt(line, 10, 64); err == nil && time.Since(time.Unix(ts, 0)).Abs() < time.Minute {
			valid = true
		}
	}
	if !valid {
		t.Fatalf("guest clock: %q", log)
	}
	m.send("exit")
	if got := m.until(prompt); !strings.Contains(got, "Roomette exited with status 0") {
		t.Fatal(got)
	}

	m.expect("write host persistent", "")
	m.send("roomette")
	m.until("linux# ")
	m.send("test ! -e /tmp/file && echo fresh")
	if got := m.until("linux# "); !strings.Contains(got, "\nfresh\n") {
		t.Fatal(got)
	}
	if _, err := m.in.Write([]byte{29}); err != nil {
		t.Fatal(err)
	}
	if got := m.until(prompt); !strings.Contains(got, "Guest stopped.") {
		t.Fatal(got)
	}
	m.expect("cat host", "persistent\n")
	m.stop()
	if got := image(t, "cat", path, "host"); got != "persistent" {
		t.Fatalf("host read %q", got)
	}
}
