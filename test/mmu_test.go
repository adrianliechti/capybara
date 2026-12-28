//go:build integration

package test

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestGuestMMU(t *testing.T) {
	mode := os.Getenv("TEST_MMU")
	if mode == "" {
		t.Skip("run make test-mmu")
	}
	m := boot(t)
	log := m.until(prompt)
	m.stop()
	checkKernel(t, log)
	t.Logf("%s\n%s", mode, log)
	result := regexp.MustCompile(`(?m)^MMU (arm64|amd64) ok checksum=125829120 elapsed_us=[1-9][0-9]*$`)
	matches := result.FindAllStringSubmatch(log, -1)
	// With the shadow MMU: programs that change sides, then all direct, first
	// with the CPU's own counter and then with one that traps.
	guests := 1
	if mode == "shadow" {
		guests = 3
		if strings.Count(log, "newcode ok\n") != 2 {
			t.Error("programs ran code that had changed")
		}
	}
	for i, match := range matches {
		if want := []string{"arm64", "amd64", "arm64"}[i%3]; match[1] != want {
			t.Fatalf("program %d is for %s, want %s", i, match[1], want)
		}
	}
	if len(matches) != 3*guests || strings.Count(log, "MMU sequence complete\n") != guests ||
		!strings.Contains(log, "MMU sequence complete\nRoomette exited with status 0\n") {
		t.Fatal("failed ARM64 → AMD64 → ARM64 memory checks")
	}
	active := regexp.MustCompile(os.Getenv("TEST_ARCH") + ` shadow MMU: runs=[1-9]\d* maps=[1-9]\d* resets=[1-9]\d* calls=[1-9]\d* ticks=[1-9]\d* aborts=[1-9]\d* steps=\d+ clocks=[1-9]`)
	if active.MatchString(log) != (mode == "shadow") {
		t.Fatal("unexpected guest execution path")
	}
}

// Boot the same launcher with the kernel's private syscall disabled:
// Roomette translates every program instead.
func TestGuestMMUUnavailable(t *testing.T) {
	if os.Getenv("TEST_MMU") != "shadow" {
		t.Skip("requires the shadow launcher")
	}
	const enableShadow = "-device loader,addr=0x41fff010,data=1,data-len=4"
	flags := os.Getenv("QEMUFLAGS")
	if !strings.Contains(flags, enableShadow) {
		t.Fatal("missing shadow MMU boot flag")
	}
	t.Setenv("QEMUFLAGS", strings.Replace(flags, enableShadow, "", 1))
	m := boot(t)
	log := m.until(prompt)
	m.stop()
	checkKernel(t, log)
	if !strings.Contains(log, "MMU sequence complete\nRoomette exited with status 0\n") || strings.Contains(log, "shadow MMU:") {
		t.Fatalf("unexpected result without the Capybara syscall\n%s", log)
	}
}
