//go:build integration

package test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the native ABI without building QEMU as a guest or using Windows.
func TestKVM(t *testing.T) {
	elf := os.Getenv("TEST_KVM")
	if elf == "" {
		t.Skip("run make test-kvm")
	}
	path := filepath.Join(t.TempDir(), "vm.img")
	image(t, "create", path, "64")
	image(t, "import-image", path, "program", elf)
	image(t, "create-volume", path, "raw", "8")
	m := withDisk(t, path)
	mode := os.Getenv("TEST_HYPERVISOR")
	want := "KVM ok"
	if mode == "off" {
		want = "KVM unavailable"
	}
	free := m.free()
	for _, permission := range []string{"off", "on", "on"} {
		arg, expected := mode, want
		if permission == "off" {
			arg, expected = "off", "KVM unavailable"
		}
		m.expect("write tiny.vm image=program guest=native cpus=2 memory=128 disk=raw hypervisor="+permission+" arg="+arg, "")
		m.send("start tiny")
		if got := m.until(prompt); !strings.Contains(got, "Started process") {
			t.Fatal(got)
		}
		exit := m.until(prompt)
		m.send("log tiny")
		log := m.until(prompt)
		if !strings.Contains(exit, "tiny exited with status 0") || !strings.Contains(log, expected+"\n") {
			t.Fatalf("exit %s\nlog %s", exit, log)
		}
		if got := m.free(); got != free {
			t.Fatalf("free memory changed from %d to %d KiB", free, got)
		}
	}
	m.stop()
}
