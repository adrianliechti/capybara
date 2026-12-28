//go:build integration

package test

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The guest has its own kernel, timer and VirtIO driver. Check userspace,
// interrupts and a complete shutdown, including the VMM's pinned RAM.
func TestLinuxGuest(t *testing.T) {
	elf := os.Getenv("TEST_LINUX")
	if elf == "" {
		t.Skip("run make test-linux")
	}
	arch := map[string]string{"arm64": "aarch64", "amd64": "x86_64"}[os.Getenv("TEST_ARCH")]
	path := filepath.Join(t.TempDir(), "linux.img")
	image(t, "create", path, "64")
	image(t, "import-image", path, "program", elf)
	m := withDisk(t, path)
	free := m.free()
	m.expect("write linux.vm image=program guest=native cpus=1 memory=256 hypervisor=on", "")
	start := time.Now()
	m.send("start linux")
	if got := m.until(prompt); !strings.Contains(got, "Started process") {
		t.Fatal(got)
	}
	m.send("attach linux")
	// Debian's BusyBox asks for the cursor position after each prompt.
	// An unanswered query makes its line editor sleep 20 ms on Enter.
	// Report column nine just as a terminal displaying "linux # " would.
	shell := func() string {
		t.Helper()
		const prompt = "linux # \x1b[6n"
		out := m.until(prompt)
		if _, err := io.WriteString(m.in, "\x1b[1;9R"); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSuffix(out, prompt)
	}
	boot := shell()
	if !strings.Contains(boot, "Linux guest ready: Linux ") || !strings.Contains(boot, " "+arch+" ") {
		t.Fatal(boot)
	}
	t.Logf("start to Linux prompt: %v", time.Since(start))
	m.send("sleep 0.02 && uname -m")
	if got := shell(); !strings.Contains(got, "\n"+arch+"\n") {
		t.Fatal(got)
	}
	m.send("/bench")
	got := shell()
	if !strings.Contains(got, "checksum=c63dbc153c6b3181\n") {
		t.Fatal(got)
	}
	t.Logf("guest: %s", got)
	start = time.Now()
	m.send("printf '%02048d\\n' 1")
	if got := shell(); !strings.Contains(got, strings.Repeat("0", 2047)+"1\n") {
		t.Fatal(got)
	}
	t.Logf("2 KiB console: %v", time.Since(start))
	// Let the guest enter WFI or HLT before waking it via the RX queue.
	// No wall-clock thresholds here, including on emulated CPUs.
	time.Sleep(250 * time.Millisecond)
	start = time.Now()
	m.send("cat /proc/interrupts")
	if got := shell(); !strings.Contains(got, "virtio0\n") {
		t.Fatal(got)
	}
	t.Logf("wake and read interrupts: %v", time.Since(start))
	m.send("exit")
	end := m.until(prompt)
	if !strings.Contains(end, "linux exited with status 0") || strings.Contains(end, "Kernel panic") {
		t.Fatal(end)
	}
	t.Log(end)
	if got := m.free(); got != free {
		t.Fatalf("free memory changed from %d to %d KiB", free, got)
	}
	m.stop()
}
