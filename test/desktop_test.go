//go:build integration

package test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The kernel interfaces under a desktop, without one: shared memory that
// passes through sockets, and pseudo-terminals.
func TestDesktopABI(t *testing.T) {
	elf := os.Getenv("TEST_DESKTOP")
	if elf == "" {
		t.Skip("run make test-desktop-abi")
	}
	path := filepath.Join(t.TempDir(), "apps.img")
	image(t, "create", path, "256")
	image(t, "import-image", path, "program", elf)
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(prompt))
	free := m.free()
	for _, cpus := range []string{"1", "4"} {
		m.expect("write abi.vm image=program guest=native memory=128 cpus="+cpus, "")
		m.send("start abi")
		m.until(prompt)
		got := m.until(prompt)
		if !strings.Contains(got, "abi exited with status 0") {
			m.send("log abi")
			t.Fatalf("%s CPUs: %s\n%s", cpus, got, m.until(prompt))
		}
		m.send("log abi")
		if log := m.until(prompt); !strings.Contains(log, "desktop ABI OK") {
			t.Fatal(log)
		}
	}
	if now := m.free(); now != free {
		t.Fatalf("shared memory or a terminal leaked, %d -> %d KiB", free, now)
	}
}
