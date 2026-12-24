//go:build integration

package test

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// slotDrive is an NVMe drive on the PCIe connector of a Raspberry Pi 5.
func slotDrive(path, opts string) []string {
	return []string{"-drive", "if=none,id=nvme0,format=raw,file=" + path, "-device", "nvme,serial=capybara,bus=pcie1.0,drive=nvme0" + opts}
}

// foreignDrive makes a drive with data that Capybara does not know, and
// returns a check that nothing else is there.
func foreignDrive(t *testing.T, path string, size int64) func() {
	t.Helper()
	if err := os.WriteFile(path, []byte("keep me"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		part, zeros := make([]byte, 1<<20), make([]byte, 1<<20)
		copy(zeros, "keep me")
		for at := int64(0); at < size; at += int64(len(part)) {
			if _, err := io.ReadFull(f, part); err != nil || !bytes.Equal(part, zeros) {
				t.Fatalf("the drive changed at %d MiB: %v", at>>20, err)
			}
			clear(zeros)
		}
	}
}

func onPi5(t *testing.T) {
	t.Helper()
	if os.Getenv("TEST_BOARD") != "pi5" {
		t.Skip("only a Raspberry Pi 5 has the connector")
	}
}

// A drive with other data stays as it is until the shell formats it. From then
// on it replaces the card.
func TestBoardNVMe(t *testing.T) {
	onPi5(t)
	path := filepath.Join(t.TempDir(), "drive.img")
	unchanged := foreignDrive(t, path, 1<<30)
	m, banner := bootCard(t, "base", slotDrive(path, "")...)
	if !strings.Contains(banner, "PCIe  /  the NVMe drive is not Capybara's and stays as it is") {
		t.Fatal(banner)
	}
	m.expect("write note card", "")
	m.expect("nvme", "1024 MiB, not in use. nvme format erases it and makes it Capybara's disk.\n")
	m.expect("nvme erase", "usage: nvme or nvme format\n")
	unchanged()
	m.expect("nvme format", "The drive is Capybara's disk from the next start on.\n")
	m.expect("cat note", "card\n")
	restart := func() {
		t.Helper()
		m.send("reboot")
		if got := m.until(prompt); !strings.Contains(got, "NVMe  /  WFS2 mounted, volumes 1007 MiB, free 1007") {
			t.Fatal(got)
		}
	}
	restart()
	m.expect("cat note", "error: file not found\n")
	m.expect("write note drive", "")
	m.expect("volume create web 500", "")
	m.expect("nvme", "1024 MiB, in use\n")
	m.expect("disk", "NVMe\n") // and nothing about the card, which nobody set up
	m.expect("nvme format", "error: the drive is in use\n")
	restart()
	m.expect("cat note", "drive\n")
	m.send("volume")
	if got := m.until(prompt); !strings.Contains(got, "disk   web") {
		t.Fatal(got)
	}
	m.stop()
	if got := image(t, "cat", path, "note"); got != "drive" {
		t.Fatal(got)
	}
	if got := image(t, "check", path); got != "WFS2 OK, 1 files verified\n" {
		t.Fatal(got)
	}
}

// The image of a card works on a drive too, here without any card. The
// emulator does the part of the bootloader.
func TestBoardNVMeImage(t *testing.T) {
	onPi5(t)
	path := filepath.Join(t.TempDir(), "drive.img")
	card(t, "base", path)
	if err := os.Truncate(path, 4<<30); err != nil {
		t.Fatal(err)
	}
	m := boot(t, slotDrive(path, "")...)
	if got := m.until(prompt); !strings.Contains(got, "NVMe  /  WFS2 mounted, first start, volumes 3822 MiB, free 3822") {
		t.Fatal(got)
	}
	m.expect("write note kept", "")
	m.send("reboot")
	if got := m.until(prompt); !strings.Contains(got, "NVMe  /  WFS2 mounted, volumes 3822 MiB") {
		t.Fatal(got)
	}
	m.expect("cat note", "kept\n")
	m.stop()
	if got := image(t, "cat", path, "note"); got != "kept" {
		t.Fatal(got)
	}
}

// Whatever is on the connector, the card still works.
func TestBoardConnector(t *testing.T) {
	onPi5(t)
	path := filepath.Join(t.TempDir(), "drive.img")
	unchanged := foreignDrive(t, path, 64<<20)
	for _, tc := range []struct {
		want string
		opts []string
	}{
		{"nothing connected", nil},
		{"the device is no NVMe drive", []string{"-device", "edu,bus=pcie1.0"}},
		{"the NVMe drive does not have sectors of 512 bytes", slotDrive(path, ",logical_block_size=4096,physical_block_size=4096")},
	} {
		m, banner := bootCard(t, "base", tc.opts...)
		if !strings.Contains(banner, "PCIe  /  "+tc.want+"\n") {
			t.Fatal(banner)
		}
		m.expect("nvme format", "no NVMe drive\n")
		m.stop()
	}
	unchanged()
}

func TestFormatNVMe(t *testing.T) {
	if !onNVMe() || os.Getenv("TEST_BOARD") != "" {
		t.Skip("run make test-pc")
	}
	path := filepath.Join(t.TempDir(), "drive.img")
	foreignDrive(t, path, 64<<20)
	m := boot(t, diskArgs(path)...)
	if got := m.until(prompt); !strings.Contains(got, "no valid filesystem") {
		t.Fatal(got)
	}
	m.expect("nvme format", "The drive is Capybara's disk from the next start on.\n")
	m.send("reboot")
	if got := m.until(prompt); !strings.Contains(got, "NVMe  /  WFS2 mounted, volumes 47 MiB, free 47") {
		t.Fatal(got)
	}
	m.expect("write note kept", "")
	m.expect("cat note", "kept\n")
	m.stop()
}
