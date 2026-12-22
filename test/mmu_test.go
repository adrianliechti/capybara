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
		t.Skip("run task test:mmu")
	}
	m := boot(t)
	log := m.until(prompt)
	m.stop()
	checkKernel(t, log)
	t.Logf("%s\n%s", mode, log)
	result := regexp.MustCompile(`(?m)^MMU (arm64|amd64) ok checksum=125829120 elapsed_us=[1-9][0-9]*$`)
	matches := result.FindAllStringSubmatch(log, -1)
	if len(matches) != 3 || matches[0][1] != "arm64" || matches[1][1] != "amd64" || matches[2][1] != "arm64" ||
		!strings.Contains(log, "MMU sequence complete\nRoomette exited with status 0\n") {
		t.Fatal("failed ARM64 → AMD64 → ARM64 memory checks")
	}
	active := regexp.MustCompile(os.Getenv("TEST_ARCH") + ` shadow MMU: runs=[1-9]\d* maps=[1-9]\d* resets=[1-9]\d* calls=[1-9]\d* ticks=[1-9]\d* aborts=[1-9]\d*`)
	if active.MatchString(log) != (mode == "shadow") {
		t.Fatal("unexpected guest execution path")
	}
}

// Boot the same launcher with the kernel's private syscall disabled.
// A requested accelerator must report the mismatch before Linux starts.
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
	if !strings.Contains(log, "accelerator unavailable") ||
		!strings.Contains(log, "Roomette exited with status 1") || strings.Contains(log, "MMU sequence complete") {
		t.Fatalf("unexpected result without the Capybara syscall\n%s", log)
	}
}
