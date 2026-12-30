//go:build integration

package test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var networkCard = regexp.MustCompile(`-device \S+,netdev=net0`)

// bootPC starts a PC with these devices besides the network.
func bootPC(t *testing.T, opts ...string) (*machine, string) {
	t.Helper()
	if !strings.Contains(os.Getenv("QEMUFLAGS"), "-machine q35") {
		t.Skip("run make test-pc")
	}
	return bootUEFI(t, opts...)
}

// bootUEFI also starts a server with an ARM64 CPU, which has less of a PC's
// devices.
func bootUEFI(t *testing.T, opts ...string) (*machine, string) {
	t.Helper()
	if !strings.Contains(os.Getenv("QEMUFLAGS"), "if=pflash") {
		t.Skip("run make test-pc or test-server")
	}
	m := boot(t, opts...)
	banner := m.until(prompt)
	checkKernel(t, banner)
	return m, banner
}

// sataDisk is on one of the six ports of the chipset.
func sataDisk(port int, path, extra string) []string {
	id := fmt.Sprintf("sata%d", port)
	return append(usbNode(id, path, ""), "-device", fmt.Sprintf("ide-hd,drive=%s-data,bus=ide.%d%s", id, port, extra))
}

func join(lists ...[]string) (all []string) {
	for _, l := range lists {
		all = append(all, l...)
	}
	return all
}

// What is on SATA disks stays, until somebody confirms that it can go. The disk
// that was the first of Capybara's stays the main one, wherever others are.
func TestPCDisks(t *testing.T) {
	dir := t.TempDir()
	foreign, blank := filepath.Join(dir, "foreign.img"), filepath.Join(dir, "blank.img")
	unchanged := partitioned(t, foreign, 1<<30)
	if err := os.WriteFile(blank, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(blank, 1<<30); err != nil {
		t.Fatal(err)
	}
	const (
		strange = "SATA disk sata: 1024 MiB, FOREIGN, not Capybara's, see disk\n"
		first   = "sata    1024 MiB, FOREIGN, "
		third   = "sata3   1024 MiB, QEMU HARDDISK, "
	)
	disks := join(sataDisk(0, foreign, ",model=FOREIGN,physical_block_size=4096"), []string{"-device", "ide-cd,bus=ide.1"}, sataDisk(2, blank, ""))
	m, banner := bootPC(t, disks...)
	if !strings.Contains(banner, "\nno disk is Capybara's, see disk\n") {
		t.Fatal(banner)
	}
	m.appears(strange)
	m.appears("SATA disk sata3: 1024 MiB, QEMU HARDDISK, not Capybara's, see disk\n")
	m.drives(first+"not Capybara's", third+"not Capybara's")
	m.expect("ls", "error: no filesystem mounted\n")
	m.expect("disk format sata2", "error: no such disk\n") // the CD drive
	m.expect("disk format sata", "sata has 1024 MiB and is not empty:\n  1023 MiB\n"+
		"Everything on it would be lost. If that is right: disk format sata erase\n")
	formatSecondary(t, m, "sata3", "")
	m.expect("write /mnt/archive/note kept", "")
	m.send("reboot")
	if got := m.until(prompt); !strings.Contains(got, "\nSATA disk  /  WFS2 mounted, volumes 1015 MiB, free 1014\n") {
		t.Fatal(got)
	}
	m.appears(strange)
	m.expect("cat note", "kept\n")
	m.drives(first+"not Capybara's", third+"Capybara's disk, in use")
	m.expect("disk format sata3 erase", "error: no such disk\n")
	unchanged()

	formatSecondary(t, m, "sata", " erase")
	m.expect("write /mnt/archive/other text", "")
	m.expect("volume create /mnt/archive/.volumes/data 10", "")
	m.send("volume")
	if got := m.until(prompt); !strings.Contains(got, "/mnt/archive/.volumes/data") {
		t.Fatal(got)
	}
	m.expect("volume create sata 10", "error: there is no such disk of Capybara\n")
	m.send("reboot")
	if got := m.until(prompt); !strings.Contains(got, "\nSATA disk  /  WFS2 mounted, volumes 1015 MiB, free 1014\n") {
		t.Fatal(got)
	}
	m.appears("SATA disk sata: 1024 MiB, FOREIGN, WFS2 mounted, volumes 1015 MiB, free 1013\n")
	m.expect("cat note", "kept\n")
	m.expect("cat /mnt/archive/other", "text\n")
	m.drives(first+"Capybara's", third+"Capybara's disk, in use")
	m.stop()
	for path, want := range map[string]string{foreign: "other", blank: "note"} {
		if got := image(t, "check", path); got != "WFS2 OK, 1 files verified\n" {
			t.Fatal(got)
		}
		image(t, "cat", path, want)
	}
}

// A disk with a bad sector leaves the others alone.
func TestPCDiskErrors(t *testing.T) {
	dir := t.TempDir()
	main, bad := filepath.Join(dir, "main.img"), filepath.Join(dir, "bad.img")
	image(t, "create", main, "1024")
	image(t, "create", bad, "1024")
	image(t, "label", bad, "archive")
	// The first file is in the first block behind the superblocks.
	const sector = 16
	fail := func(kind, at string) string {
		return ",inject-error." + at + ".event=none,inject-error." + at + ".iotype=" + kind + ",inject-error." + at + ".errno=5,inject-error." + at + ".sector=" + fmt.Sprint(sector)
	}
	m, banner := bootPC(t, append(sataDisk(0, main, ""),
		"-blockdev", "driver=raw,node-name=bad,file.driver=blkdebug,file.image.driver=file,file.image.filename="+bad+
			strings.ReplaceAll(fail("read", "0"), "inject", "file.inject")+strings.ReplaceAll(fail("write", "1"), "inject", "file.inject"),
		"-device", "ide-hd,drive=bad,bus=ide.2,rerror=report,werror=report")...)
	if !strings.Contains(banner, "\nSATA disk  /  WFS2 mounted") {
		t.Fatal(banner)
	}
	m.appears("SATA disk sata2: 1024 MiB, QEMU HARDDISK, WFS2 mounted, volumes 1015 MiB, free 1014\n")
	m.expect("write /mnt/archive/note text", "error: disk I/O failed\n")
	m.expect("write note works", "")
	m.expect("cat note", "works\n")
	m.drives("sata    1024 MiB, QEMU HARDDISK, Capybara's disk, in use",
		fmt.Sprintf("sata2   1024 MiB, QEMU HARDDISK, Capybara's, errors 1, the last at sector %d", sector))
	m.stop()
}

// A disk that does not answer any more is given up, while the rest goes on.
func TestPCDiskHangs(t *testing.T) {
	dir := t.TempDir()
	main, slow := filepath.Join(dir, "main.img"), filepath.Join(dir, "slow.img")
	image(t, "create", main, "1024")
	image(t, "create", slow, "1024")
	image(t, "label", slow, "archive")
	socket := controlSocket(t)
	m, _ := bootPC(t, join(sataDisk(0, main, ""), []string{"-qmp", "unix:" + socket + ",server=on,wait=off",
		"-object", "throttle-group,id=group",
		"-blockdev", "driver=throttle,node-name=slow,throttle-group=group,file.driver=raw,file.file.driver=file,file.file.filename=" + slow,
		"-device", "ide-hd,drive=slow,bus=ide.1"})...)
	m.appears("SATA disk sata2: 1024 MiB, QEMU HARDDISK, WFS2 mounted, volumes 1015 MiB, free 1014\n")
	m.expect("write /mnt/archive/note text", "")
	command := control(t, socket)
	command("qom-set", map[string]any{"path": "/objects/group", "property": "limits", "value": map[string]any{"bps-total": 1}})
	start := time.Now()
	m.send("write /mnt/archive/note again")
	got := m.until(prompt)
	if !strings.Contains(got, "error: disk I/O failed\n") {
		t.Fatal(got)
	}
	took := time.Since(start)
	t.Log("the disk was given up after", took)
	if took > 50*time.Second {
		t.Fatal(took)
	}
	m.appears("SATA disk sata2: it does not answer any more.\n")
	start = time.Now()
	m.expect("write /mnt/archive/note more", "error: filesystem is read-only\n")
	m.expect("cat /mnt/archive/note", "error: disk I/O failed\n")
	m.expect("write note works", "")
	if took := time.Since(start); took > 5*time.Second {
		t.Fatal(took)
	}
	m.drives("sata    1024 MiB, QEMU HARDDISK, Capybara's disk, in use", "sata2   not usable, it does not answer any more")
	m.stop()
}

// Screen and keyboard, and a USB disk next to a SATA disk. The keyboard and the
// disk are on different controllers, one of them behind a bridge.
func TestPCUSB(t *testing.T) {
	for _, controller := range []string{"qemu-xhci", "nec-usb-xhci"} {
		t.Run(controller, func(t *testing.T) {
			dir := t.TempDir()
			main, stick := filepath.Join(dir, "main.img"), filepath.Join(dir, "stick.img")
			image(t, "create", main, "1024")
			unchanged := partitioned(t, stick, 1<<30)
			socket := controlSocket(t)
			m, banner := bootPC(t, join(sataDisk(3, main, ""), usbNode("stick", stick, ""), []string{
				"-qmp", "unix:" + socket + ",server=on,wait=off", "-device", "VGA",
				"-device", "pcie-root-port,id=root,chassis=1", "-device", controller + ",id=one,bus=root", "-device", controller + ",id=two",
				"-device", "usb-hub,bus=one.0,port=1", "-device", "usb-kbd,id=keys,bus=one.0,port=1.2",
				"-device", "usb-storage,id=stick,drive=stick-data,bus=two.0,port=2"})...)
			if !strings.Contains(banner, "\n3 USB devices, keyboard (US layout), presses 0\n") {
				t.Fatal(banner)
			}
			m.appears(stranger)
			command := control(t, socket)
			before := brightPixels(t, command)
			pressKeys(command, "h", "e", "l", "p", "ret")
			if got := m.until(prompt); !strings.HasPrefix(got, "help\n  ls") {
				t.Fatal(got)
			}
			if after := brightPixels(t, command); before < 500 || after < 2*before {
				t.Fatalf("%d bright pixels before help, %d after", before, after)
			}
			unchanged()
			formatSecondary(t, m, "usb", " erase")
			line := strings.Repeat("0123456789", 70)
			for range 100 {
				m.expect("append /mnt/archive/long "+line, "")
			}
			command("device_del", map[string]any{"id": "stick"})
			m.appears("USB disk usb: it is gone.\n")
			m.expect("write note works", "")
			time.Sleep(500 * time.Millisecond)
			command("device_add", map[string]any{"driver": "usb-storage", "id": "stick", "bus": "one.0", "port": "2", "drive": "stick-data"})
			m.appears(mounted + "1013\n")
			m.expect("ls /mnt/archive/", "70000  long\n")
			chooseByKeys(m, command)
			command("device_del", map[string]any{"id": "keys"})
			m.appears("USB keyboard disconnected.\n")
			m.stop()
			if got := image(t, "check", stick); got != "WFS2 OK, 1 files verified\n" {
				t.Fatal(got)
			}
		})
	}
}

// The console of a cloud's server has its keyboard where the first PCs had it.
func TestPCPS2(t *testing.T) {
	socket := controlSocket(t)
	m, banner := bootPC(t, "-qmp", "unix:"+socket+",server=on,wait=off", "-device", "VGA")
	if !strings.Contains(banner, "\n0 USB devices, PS/2 keyboard (US layout)\n") {
		t.Fatal(banner)
	}
	command := control(t, socket)
	pressKeys(command, "h", "e", "l", "p", "x", "backspace", "ret")
	if got := m.until(prompt); !strings.Contains(got, "\n  ls [DIR]") {
		t.Fatal(got)
	}
	pressKeys(command, "up", "ret")
	if got := m.until(prompt); !strings.Contains(got, "\n  ls [DIR]") {
		t.Fatal(got)
	}
	m.stop()
}

// The screen of a server whose graphics card has no picture of the firmware's,
// with a USB keyboard.
func TestPCGraphics(t *testing.T) {
	socket := controlSocket(t)
	m, _ := bootUEFI(t, "-qmp", "unix:"+socket+",server=on,wait=off", "-device", "virtio-gpu-pci",
		"-device", "qemu-xhci,id=usb", "-device", "usb-kbd,bus=usb.0")
	command := control(t, socket)
	time.Sleep(500 * time.Millisecond)
	before := brightPixels(t, command)
	pressKeys(command, "h", "e", "l", "p", "ret")
	if got := m.until(prompt); !strings.Contains(got, "\n  ls [DIR]") {
		t.Fatal(got)
	}
	time.Sleep(500 * time.Millisecond)
	if after := brightPixels(t, command); before < 200 || after < 2*before {
		t.Fatalf("%d bright pixels before help, %d after", before, after)
	}
	m.stop()
}

// Debian keeps its changes on the first volume. A whole disk is none, even if
// it starts with zeros as a new volume does.
func TestPCWhole(t *testing.T) {
	elf := os.Getenv("TEST_IMAGE")
	if elf == "" {
		t.Skip("run make test-storage")
	}
	dir := t.TempDir()
	main, whole := filepath.Join(dir, "main.img"), filepath.Join(dir, "whole.img")
	image(t, "create", main, "2048")
	image(t, "import-image", main, "mola", elf)
	foreignDrive(t, whole, 8<<30)
	f, err := os.OpenFile(whole, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.WriteAt(make([]byte, 4096), 0)
	f.WriteAt([]byte("keep me"), 1<<20)
	// QEMU connects the main disk to a later port, if it is on SATA too.
	m, _ := bootPC(t, append(diskArgs(main), sataDisk(0, whole, "")...)...)
	m.appears("SATA disk sata: 8192 MiB, QEMU HARDDISK, not Capybara's, see disk\n")
	m.expect("write web.vm image=mola memory=256 disk=sata", "")
	m.send("start web")
	m.until("Started process 1.\n" + prompt)
	m.send("attach 1")
	m.until(linux)
	m.ask(linux, "blockdev --getsize64 /dev/vdb", "\n8589934592\n")
	m.ask(linux, "cmp -n 4096 /dev/vdb /dev/zero && echo zeros", "\nzeros\n")
	m.ask(linux, "tail -c +1048577 /dev/vdb | head -c 7; echo", "\nkeep me\n")
	m.ask(linux, "echo changed | dd of=/dev/vdb bs=1M seek=8191 conv=fsync", "")
	m.detach()
	m.drives("sata    8192 MiB, QEMU HARDDISK, not Capybara's, used by web")
	m.expect("disk format sata erase", "error: a guest uses the disk\n")
	m.attach(1, linux)
	m.send("exit")
	m.until(prompt)
	m.stop()
	got := make([]byte, 7)
	if _, err := f.ReadAt(got, 8191<<20); err != nil || string(got) != "changed" {
		t.Fatalf("the data of the guest is not on the disk: %q, %v", got, err)
	}
}

// A USB disk is the main one if there is no other.
func TestPCUSBMain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "main.img")
	image(t, "create", path, "1024")
	m, banner := bootUEFI(t, join(usbNode("stick", path, ""), []string{"-device", "qemu-xhci,id=usb", "-device", "usb-storage,drive=stick-data,bus=usb.0"})...)
	if !strings.Contains(banner, "\nUSB disk  /  WFS2 mounted, volumes 1015 MiB, free 1014\n") {
		t.Fatal(banner)
	}
	m.expect("write note kept", "")
	m.stop()
	if got := image(t, "cat", path, "note"); got != "kept" {
		t.Fatal(got)
	}
}

// Devices are behind bridges and on a second root bus, with many that Capybara
// does not know, or there are none at all.
func TestPCDevices(t *testing.T) {
	path := filepath.Join(t.TempDir(), "main.img")
	image(t, "create", path, "1024")
	flags := os.Getenv("QEMUFLAGS")
	t.Run("bridges", func(t *testing.T) {
		t.Setenv("QEMUFLAGS", networkCard.ReplaceAllString(flags, "-device pxb-pcie,id=far,bus_nr=128 "+
			"-device pcie-root-port,id=far1,bus=far,chassis=1 -device pcie-root-port,id=near,bus=pcie.0,chassis=2 "+
			"-device x3130-upstream,id=up,bus=near -device xio3130-downstream,id=down1,bus=up,chassis=3 -device xio3130-downstream,id=down2,bus=up,chassis=4 "+
			"-device edu,bus=pcie.0 -device virtio-gpu-pci,bus=pcie.0 -device ich9-intel-hda,bus=pcie.0 -device usb-ehci,bus=pcie.0 -device sdhci-pci,bus=pcie.0 "+
			"-device e1000e,netdev=net0,bus=down2"))
		m, banner := bootPC(t, append(usbNode("far", path, ""), "-device", "nvme,serial=far,drive=far-data,bus=far1")...)
		for _, want := range []string{"\nNVMe  /  WFS2 mounted, volumes 1015 MiB, free 1014\n", "\nIntel 82574L  /  10.0.2.15"} {
			if !strings.Contains(banner, want) {
				t.Fatalf("no %q in %s", want, banner)
			}
		}
		m.expect("write note far", "")
		m.expect("cat note", "far\n")
		m.stop()
	})
	t.Run("none", func(t *testing.T) {
		t.Setenv("QEMUFLAGS", networkCard.ReplaceAllString(flags, ""))
		m, banner := bootPC(t)
		if !strings.Contains(banner, "\nno NVMe, SATA or SCSI disk\n0 USB devices, PS/2 keyboard (US layout)\nno supported network controller\n") {
			t.Fatal(banner)
		}
		m.expect("disk", "no disks\n")
		m.expect("ls", "error: no filesystem mounted\n")
		m.stop()
	})
}

// The disks of a cloud's server are behind VirtIO's SCSI controller. Those that
// Capybara has not prepared stay as they are.
func TestPCSCSI(t *testing.T) {
	// Hetzner has all volumes at the first target.
	for name, place := range map[string]string{"units": "scsi-id=0,lun=1", "targets": "scsi-id=3"} {
		t.Run(name, func(t *testing.T) { testSCSI(t, place) })
	}
}

func testSCSI(t *testing.T, place string) {
	dir := t.TempDir()
	foreign, blank := filepath.Join(dir, "foreign.img"), filepath.Join(dir, "blank.img")
	unchanged := partitioned(t, foreign, 1<<30)
	if err := os.WriteFile(blank, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(blank, 1<<30); err != nil {
		t.Fatal(err)
	}
	const (
		strange = "SCSI disk scsi: 1024 MiB, QEMU QEMU HARDDISK, not Capybara's, see disk\n"
		first   = "scsi    1024 MiB, QEMU QEMU HARDDISK, "
		second  = "scsi2   1024 MiB, QEMU QEMU HARDDISK, "
	)
	m, banner := bootUEFI(t, join([]string{"-device", "pcie-root-port,id=scsiport", "-device", "virtio-scsi-pci,id=scsi,bus=scsiport",
		"-device", "scsi-cd,bus=scsi.0,scsi-id=1"},
		usbNode("foreign", foreign, ""), []string{"-device", "scsi-hd,bus=scsi.0,scsi-id=0,drive=foreign-data"},
		usbNode("blank", blank, ""), []string{"-device", "scsi-hd,bus=scsi.0,drive=blank-data," + place})...)
	if !strings.Contains(banner, "\nno disk is Capybara's, see disk\n") {
		t.Fatal(banner)
	}
	m.appears(strange)
	m.appears("SCSI disk scsi2: 1024 MiB, QEMU QEMU HARDDISK, not Capybara's, see disk\n")
	m.drives(first+"not Capybara's", second+"not Capybara's")
	m.expect("disk format scsi3", "error: no such disk\n")
	m.expect("disk format scsi", "scsi has 1024 MiB and is not empty:\n  1023 MiB\n"+
		"Everything on it would be lost. If that is right: disk format scsi erase\n")
	formatSecondary(t, m, "scsi2", "")
	m.expect("write /mnt/archive/note kept", "")
	m.send("reboot")
	if got := m.until(prompt); !strings.Contains(got, "\nSCSI disk  /  WFS2 mounted, volumes 1015 MiB, free 1014\n") {
		t.Fatal(got)
	}
	m.appears(strange)
	m.expect("cat note", "kept\n")
	m.drives(first+"not Capybara's", second+"Capybara's disk, in use")
	m.stop()
	unchanged()
	if got := image(t, "check", blank); !strings.HasPrefix(got, "WFS2 OK") {
		t.Fatal(got)
	}
}

// The controllers that the emulator has. The one of Realtek only shares a part
// with those in PCs, and has no interrupt that the kernel can use.
func TestPCNetwork(t *testing.T) {
	flags := os.Getenv("QEMUFLAGS")
	if !strings.Contains(flags, "if=pflash") {
		t.Skip("run make PLATFORM=pc test")
	}
	// More than 700 TCP segments wrap even the largest receive ring.
	data := make([]byte, 1<<20)
	for i := range data {
		data[i] = byte(i*193 + i/251)
	}
	url := servePage(t, data)
	tail := data[len(data)-137:]
	small := servePage(t, tail)
	for device, name := range map[string]string{"e1000e": "Intel 82574L", "igb": "Intel 82576", "rtl8139": "Realtek RTL8139",
		"virtio-net-pci": "VirtIO network", "virtio-net-pci,disable-legacy=on,vectors=0": "VirtIO network"} {
		// Keep commas from the subtest name out of QEMU's -drive argument.
		disk := filepath.Join(t.TempDir(), "network.img")
		t.Run(device, func(t *testing.T) {
			t.Setenv("QEMUFLAGS", networkCard.ReplaceAllString(flags, "-device "+device+",netdev=net0"))
			image(t, "create", disk, "64")
			m, banner := bootUEFI(t, diskArgs(disk)...)
			if !strings.Contains(banner, "\n"+name+"  /  10.0.2.15") {
				t.Fatal(banner)
			}
			m.send("ping 10.0.2.2")
			if got := m.until(prompt); !strings.Contains(got, "32 bytes from 10.0.2.2 in ") {
				t.Fatal(got)
			}
			m.expect("wget "+url+" payload", fmt.Sprintf("saved %d bytes\n", len(data)))
			m.send("reboot") // the firmware has not reset it
			if got := m.until(prompt); !strings.Contains(got, "\n"+name+"  /  10.0.2.15") {
				t.Fatal(got)
			}
			// A short reply after reinitialization must not wait for
			// another descriptor to fill a batch.
			m.expect("wget "+small+" tail", fmt.Sprintf("saved %d bytes\n", len(tail)))
			m.stop()
			if got := image(t, "cat", disk, "tail"); got != string(tail) {
				t.Fatal("bad short transfer after reboot")
			}
			if got := image(t, "cat", disk, "payload"); got != string(data) {
				t.Fatalf("corrupted TCP transfer, read %d bytes", len(got))
			}
		})
	}
	if os.Getenv("TEST_ARCH") == "arm64" {
		t.Run("prefer-virtio", func(t *testing.T) {
			t.Setenv("QEMUFLAGS", networkCard.ReplaceAllString(flags, "-device e1000e -device virtio-net-pci,netdev=net0"))
			m, banner := bootUEFI(t)
			if !strings.Contains(banner, "\nVirtIO network  /  10.0.2.15") {
				t.Fatal(banner)
			}
			m.stop()
		})
	}
	t.Run("unknown", func(t *testing.T) {
		t.Setenv("QEMUFLAGS", networkCard.ReplaceAllString(flags, "-device vmxnet3,netdev=net0 -device e1000e"))
		m, banner := bootUEFI(t)
		if !strings.Contains(banner, "\nno driver for the network controller 15ad:07b0\nIntel 82574L  /  waiting for DHCP\n") {
			t.Fatal(banner)
		}
		m.stop()
	})
}
