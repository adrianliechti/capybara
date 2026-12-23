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

// The full path is QEMU -> Capybara -> user-mode Go VMM -> Linux.
// Wait for replies at each prompt so the test exercises blocking console I/O.
func TestGuest(t *testing.T) {
	kind := os.Getenv("TEST_GUEST")
	if kind == "" {
		t.Skip("optional Linux boot, run task test:roomette or task test:debian")
	}
	path := filepath.Join(t.TempDir(), "capybara.img")
	image(t, "create", path)
	m := boot(t, "-drive", "if=none,id=d0,format=raw,file="+path, "-device", "virtio-blk-device,drive=d0")
	if kind == "hello" {
		log := m.until(prompt)
		checkKernel(t, log)
		if !strings.Contains(log, "hello from Linux ") || !strings.Contains(log, "aarch64\nRoomette exited with status 0") {
			t.Fatal(log)
		}
		// The stock example finds the shadow MMU by itself, but only where
		// MMU=shadow has the kernel offer it.
		if strings.Contains(log, "shadow MMU:") && os.Getenv("TEST_MMU") != "shadow" {
			t.Fatalf("the shadow MMU ran without MMU=shadow: %s", log)
		}
		m.stop()
		return
	}

	machine := "aarch64" // Mola's Debian distribution is ARM64.
	if kind == "roomette" && os.Getenv("TEST_ARCH") == "amd64" {
		machine = "x86_64"
	}
	guestPrompt := "linux# "
	if kind == "debian" || kind == "wingman" {
		guestPrompt = "debian# "
	}
	banner := m.until(guestPrompt)
	checkKernel(t, banner)
	if !strings.Contains(banner, "WFS1 mounted") ||
		!strings.Contains(banner, "Linux ") || !strings.Contains(banner, machine) {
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
	check("uname -srm", machine)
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
	// Roomette translates a shell that waits for input. One that computes
	// runs directly, if the image has a backend.
	check("i=0; while [ $i -lt 200000 ]; do i=$((i+1)); done; echo count $i", "\ncount 200000\n")
	m.send("exit")
	exit := m.until(prompt)
	if !strings.Contains(exit, "Roomette exited with status 0") {
		t.Fatal(exit)
	}
	// A boot can succeed through translation even if the requested
	// backend never ran. Mola's plain Debian image only runs ARM64.
	arch := os.Getenv("TEST_ARCH")
	if kind != "debian" || arch == "arm64" {
		if strings.Contains(exit, arch+" shadow MMU: runs=") != (os.Getenv("TEST_MMU") == "shadow") {
			t.Fatalf("unexpected guest execution path: %s", exit)
		}
	}

	m.expect("write host persistent", "")
	m.send("roomette")
	busyboxArch := "aarch64"
	if os.Getenv("TEST_ARCH") == "amd64" {
		busyboxArch = "x86_64"
	}
	if banner := m.until("linux# "); !strings.Contains(banner, busyboxArch) {
		t.Fatalf("restarted BusyBox architecture: %s", banner)
	}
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
