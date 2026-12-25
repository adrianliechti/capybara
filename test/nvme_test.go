//go:build integration

package test

import (
	"bytes"
	"errors"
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
	m.drives("card    3839 MiB, Capybara's disk, in use", "nvme    1024 MiB, not in use")
	m.expect("disk erase nvme", "usage: disk, disk test [/mnt/NAME] [MIB], disk mount DEVICE [ro], disk unmount DEVICE, disk label DEVICE NAME or disk format DEVICE\n")
	m.expect("disk format card", "error: the disk is in use\n")
	m.expect("disk format usb", "error: no such disk\n")
	m.expect("disk format nvme", "nvme has 1024 MiB and is not empty\n"+
		"Everything on it would be lost. If that is right: disk format nvme erase\n")
	m.expect("disk format nvme now", "usage: disk format NAME erase\n")
	unchanged()
	m.expect("disk format nvme erase", "This is Capybara's disk from the next start on.\n")
	m.expect("cat note", "card\n")
	restart := func(free string) {
		t.Helper()
		m.send("reboot")
		if got := m.until(prompt); !strings.Contains(got, "NVMe  /  WFS2 mounted, volumes 1015 MiB, free "+free) {
			t.Fatal(got)
		}
	}
	restart("1014")
	m.expect("cat note", "error: file not found\n")
	m.expect("write note drive", "")
	m.expect("volume create web 500", "")
	m.drives("card    3839 MiB, not in use", "nvme    1024 MiB, Capybara's disk, in use")
	m.expect("disk format nvme erase", "error: the disk is in use\n")
	m.expect("disk format card erase", "error: a card also has the boot files, so write an image to it on another computer\n")
	restart("1013")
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
	if got := m.until(prompt); !strings.Contains(got, "NVMe  /  WFS2 mounted, first start, volumes 3830 MiB, free 3829") {
		t.Fatal(got)
	}
	m.expect("write note kept", "")
	m.send("reboot")
	if got := m.until(prompt); !strings.Contains(got, "NVMe  /  WFS2 mounted, volumes 3830 MiB") {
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
		m.expect("disk format nvme erase", "error: no such disk\n")
		m.stop()
	}
	unchanged()
}

// Capybara takes the link to RP1 as it is if the firmware left it up. All other
// tests have it down.
func TestBoardLink(t *testing.T) {
	onPi5(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "pcie2-preinit=off", "pcie2-preinit=on", 1))
	if !strings.Contains(os.Getenv("QEMUFLAGS"), "pcie2-preinit=on") {
		t.Fatal("the machine has no such setting")
	}
	m, banner := bootCard(t, "base", "-device", "usb-kbd")
	if !strings.Contains(banner, "\n2 USB devices, keyboard (US layout), presses 0\n") {
		t.Fatal(banner)
	}
	m.stop()
}

// The command that prepares a disk, on QEMU's machine and on a PC. One that is
// all zero needs no second word.
func TestFormatDisk(t *testing.T) {
	if os.Getenv("TEST_BOARD") != "" || onSATA() {
		t.Skip("the boards and SATA disks have tests of their own")
	}
	name := "virtio  "
	if onNVMe() {
		name = "nvme    "
	}
	blank := filepath.Join(t.TempDir(), "blank.img")
	if err := errors.Join(os.WriteFile(blank, nil, 0600), os.Truncate(blank, 64<<20)); err != nil {
		t.Fatal(err)
	}
	m := boot(t, diskArgs(blank)...)
	m.until(prompt)
	m.expect("disk format "+strings.TrimSpace(name), "This is Capybara's disk from the next start on.\n")
	m.stop()

	path := filepath.Join(t.TempDir(), "drive.img")
	unchanged := foreignDrive(t, path, 64<<20)
	m = boot(t, diskArgs(path)...)
	if got := m.until(prompt); !strings.Contains(got, strangeDisk()) {
		t.Fatal(got)
	}
	m.drives(name + "64 MiB, not in use")
	m.expect("disk format", "usage: disk, disk test [/mnt/NAME] [MIB], disk mount DEVICE [ro], disk unmount DEVICE, disk label DEVICE NAME or disk format DEVICE\n")
	m.expect("disk format "+strings.TrimSpace(name), strings.TrimSpace(name)+" has 64 MiB and is not empty\n"+
		"Everything on it would be lost. If that is right: disk format "+strings.TrimSpace(name)+" erase\n")
	unchanged()
	m.expect("disk format "+strings.TrimSpace(name)+" erase", "This is Capybara's disk from the next start on.\n")
	m.drives(name + "64 MiB, Capybara's disk from the next start on")
	m.send("reboot")
	if got := m.until(prompt); !strings.Contains(got, "WFS2 mounted, volumes 55 MiB, free 54") {
		t.Fatal(got)
	}
	m.drives(name + "64 MiB, Capybara's disk, in use")
	m.expect("write note kept", "")
	m.expect("cat note", "kept\n")
	m.stop()
}
