//go:build integration

package test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The same graphical console runs before a native application takes the
// screen and when it exits. A second input device must not hide the keyboard.
func TestVirtioDisplay(t *testing.T) {
	if os.Getenv("TEST_BOARD") != "" || os.Getenv("TEST_DISK") != "virtio-blk-device" {
		t.Skip("requires a VirtIO MMIO machine")
	}
	socket := controlSocket(t)
	disk := filepath.Join(t.TempDir(), "console.img")
	elf := filepath.Join(t.TempDir(), "display.elf")
	build := exec.Command("go", "build", "-trimpath", "-o", elf, "native/display.go")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+os.Getenv("TEST_ARCH"))
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building display client: %v\n%s", err, out)
	}
	image(t, "create", disk, "32")
	image(t, "import-image", disk, "program", elf)
	m := boot(t, append(diskArgs(disk),
		"-qmp", "unix:"+socket+",server=on,wait=off",
		"-device", "virtio-gpu-device",
		"-device", "virtio-keyboard-device",
		"-device", "virtio-mouse-device")...)
	banner := m.until(prompt)
	if strings.Contains(banner, "initialization failed") {
		t.Fatal(banner)
	}
	cmd := control(t, socket)
	before := brightPixels(t, cmd)
	if before < 400 {
		t.Fatalf("empty Virtual GPU output (%d pixels): %s", before, banner)
	}
	pressKeys(cmd, "h", "e", "l", "p", "ret")
	if got := m.until(prompt); !strings.HasPrefix(got, "help\n  ls") {
		t.Fatal(got)
	}
	if after := brightPixels(t, cmd); after <= before {
		t.Fatalf("keyboard output missing: %d bright pixels before help, %d after", before, after)
	}
	// The serial shell remains independent of local input. Open a
	// window, attempt to take it from another process, then force the
	// first one to exit using the physical keyboard.
	free := m.free()
	run := func(name string, enabled bool) {
		t.Helper()
		config := "image=program guest=native arg=" + name
		if enabled {
			config += " display=on"
		}
		m.expect("write "+name+".vm "+config, "")
		m.send("start " + name)
		m.until(prompt)
		if name == "owner" {
			m.send("attach owner")
			m.until("display acquired\n")
			m.detach()
			return
		}
		if got := m.until(prompt); !strings.Contains(got, name+" exited with status 0") {
			m.send("log " + name)
			t.Fatal(got, m.until(prompt))
		}
	}
	run("denied", false)
	run("owner", true)
	if n := brightPixels(t, cmd); n != 640*480 {
		t.Fatal("wrong full-screen pixel count", n)
	}
	run("busy", true)
	pressKeys(cmd, "x") // must not type into the hidden shell
	cmd("send-key", map[string]any{"keys": []map[string]string{
		{"type": "qcode", "data": "ctrl"}, {"type": "qcode", "data": "bracket_right"},
	}, "hold-time": 30})
	m.until("owner exited with status 130\n")
	m.until(prompt)
	if n := brightPixels(t, cmd); n == 0 || n >= 640*480 {
		t.Fatal("missing console after forced exit", n)
	}
	run("close", true)
	if now := m.free(); now != free {
		t.Fatalf("display leaked memory: %d -> %d KiB free", free, now)
	}
	m.stop()
}
