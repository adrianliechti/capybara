//go:build integration

package test

import (
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// usbPorts returns two USB 3 ports of the board. A Pi 4 needs a controller for
// that, which stands for its VL805. Without a port, QEMU would put a slow hub
// before a device.
func usbPorts() (ports [2]string, opts []string) {
	if os.Getenv("TEST_BOARD") == "pi4" {
		return [2]string{"bus=xhci.0,port=1", "bus=xhci.0,port=2"}, []string{"-device", "qemu-xhci,id=xhci,bus=pcie.1"}
	}
	return [2]string{"bus=usb-bus.0,port=1", "bus=usb-bus.1,port=1"}, nil
}

// twoSticks connects two disks. The emulated Pi 5 aborts if both controllers
// have a device of the same kind, so there both are behind a hub.
func twoSticks(first, second, extra string) []string {
	ports, opts := usbPorts()
	if os.Getenv("TEST_BOARD") == "pi5" {
		opts = append(opts, "-device", "usb-hub,"+ports[0])
		ports = [2]string{ports[0] + ".1", ports[0] + ".2"}
	}
	opts = append(append(opts, usbNode("stick", first, "")...), usbNode("other", second, extra)...)
	return append(opts, "-device", "usb-storage,id=stick,drive=stick-data,"+ports[0], "-device", "usb-storage,drive=other-data,"+ports[1])
}

// usbNode is what a USB disk holds. It stays when the disk is pulled out.
func usbNode(id, path, extra string) []string {
	return []string{"-blockdev", "driver=raw,node-name=" + id + "-data,file.driver=file,file.filename=" + path + extra}
}

// usbStick connects a disk to a port of the board.
func usbStick(path string) []string {
	ports, opts := usbPorts()
	opts = append(opts, usbNode("stick", path, "")...)
	return append(opts, "-device", "usb-storage,drive=stick-data,"+ports[0])
}

// usbImage makes a disk that Capybara has prepared.
func usbImage(t *testing.T, path, mib string) {
	t.Helper()
	if out, err := exec.Command(os.Getenv("DISK_TOOL"), "create", path, mib).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	diskTool(t, "label", path, "archive")
}

func formatSecondary(t *testing.T, m *machine, device, erase string) {
	t.Helper()
	m.send("disk format " + device + erase)
	got := m.until(prompt)
	if !strings.Contains(got, "WFS2 mounted, volumes 1015 MiB, free 1014\n") || !strings.Contains(got, "/mnt/disk-") || !strings.Contains(got, "  UUID ") {
		t.Fatal(got)
	}
	if device == "sata3" && !strings.Contains(got, "mounted at /.") {
		t.Fatal(got)
	}
	m.ask(prompt, "disk label "+device+" archive", "/mnt/archive  UUID ")
}

// partitioned makes a disk with one partition that starts with "keep me", and
// returns a check that nothing changed.
func partitioned(t *testing.T, path string, size int64) func() {
	t.Helper()
	unchanged := foreignDrive(t, path, size)
	head, first := make([]byte, 512), make([]byte, 512)
	copy(first, "keep me")
	copy(head[440:], "sign")
	head[446+4], head[510], head[511] = 7, 0x55, 0xaa
	binary.LittleEndian.PutUint32(head[446+8:], 2048)
	binary.LittleEndian.PutUint32(head[446+12:], uint32(size>>9)-2048)
	put := func(a, b []byte) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		f.WriteAt(a, 0)
		if _, err := f.WriteAt(b, 1<<20); err != nil {
			t.Fatal(err)
		}
	}
	put(head, first)
	return func() {
		t.Helper()
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		a, b := make([]byte, 512), make([]byte, 512)
		f.ReadAt(a, 0)
		if _, err := f.ReadAt(b, 1<<20); err != nil || string(a) != string(head) || string(b) != string(first) {
			t.Fatal("the partition or its table changed", err)
		}
		put(first, make([]byte, 512))
		unchanged() // the rest is as foreignDrive left it
		put(head, first)
	}
}

const (
	mounted  = "USB disk usb: 1024 MiB, QEMU QEMU HARDDISK, WFS2 mounted, volumes 1015 MiB, free "
	stranger = "USB disk usb: 1024 MiB, QEMU QEMU HARDDISK, not Capybara's, see disk\n"
	fromCard = "card    3839 MiB, Capybara's disk, in use"
)

// appears waits for a message of the kernel, and then for the prompt. It may
// have come already, with another one or before somebody chose a password.
func (m *machine) appears(message string) {
	m.t.Helper()
	if !strings.Contains(m.early, message) {
		m.early = m.until(message)
		m.early += m.until(prompt)
		return
	}
	// The kernel may be about to show the prompt once more.
	early := m.early
	m.send("sync")
	m.until("unknown command, try help\n" + prompt)
	m.early = early
}

// A disk with other data stays as it is until somebody confirms that it can go.
// From then on it has files and volumes next to those of the card.
func TestBoardUSBDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stick.img")
	unchanged := partitioned(t, path, 1<<30)
	m, _ := bootCard(t, "base", usbStick(path)...)
	m.appears(stranger)
	m.drives(fromCard, "usb     1024 MiB, QEMU QEMU HARDDISK, not Capybara's")
	m.expect("ls /mnt/archive/", "error: no filesystem mounted\n")
	m.expect("write /mnt/archive/note text", "error: no filesystem mounted\n")
	m.expect("volume create /mnt/archive/.volumes/data 10", "error: there is no such disk of Capybara\n")
	m.expect("volume create usb 10", "error: there is no such disk of Capybara\n")
	m.send("disk")
	port := usbPath(t, m.until(prompt), "usb")
	m.expect("disk format /dev/disk/by-path/usb-255-255", "error: no such disk\n")
	m.expect("disk format usb2", "error: no such disk\n")
	m.expect("disk format usb yes", "usage: disk format NAME erase\n")
	m.expect("disk format usb", "usb has 1024 MiB and is not empty:\n  1023 MiB\n"+
		"Everything on it would be lost. If that is right: disk format usb erase\n")
	m.send("reboot")
	m.until(prompt)
	m.appears(stranger)
	unchanged()
	m.expect("write note card", "")
	m.expect("volume create data 20", "")
	formatSecondary(t, m, port, " erase")
	m.drives(fromCard, "usb     1024 MiB, QEMU QEMU HARDDISK, Capybara's")
	m.expect("write /mnt/archive/note stick", "")
	m.expect("mkdir /mnt/archive/etc", "")
	m.expect("mv /mnt/archive/note /mnt/archive/etc", "")
	m.expect("mv note /mnt/archive/etc", "error: it is on another disk\n")
	line := strings.Repeat("0123456789", 70)
	for range 100 {
		m.expect("append /mnt/archive/long "+line, "")
	}
	m.expect("volume create /mnt/archive/.volumes/data 100", "")
	m.expect("volume create /mnt/archive/.volumes/data 100", "error: destination already exists\n")
	m.send("reboot")
	m.until(prompt)
	m.appears(mounted + "1012\n")
	m.expect("cat note", "card\n")
	m.expect("cat /mnt/archive/etc/note", "stick\n")
	m.expect("ls /mnt/archive/", "dir  etc/\n70000  long\n")
	m.send("volume")
	got := m.until(prompt)
	for _, want := range []string{"\ndisk   data  20 MiB", "\ndisk   /mnt/archive/.volumes/data  100 MiB", "\nfree   3828 of 3830 MiB\n", "\nfree   /mnt/archive/.volumes/  1012 of 1015 MiB\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("no %q in %s", want, got)
		}
	}
	m.expect("volume rm /mnt/archive/.volumes/data", "")
	m.expect("disk format usb", "usb has 1024 MiB and is not empty. It has files and volumes of Capybara.\n"+
		"Everything on it would be lost. If that is right: disk format usb erase\n")
	m.expect("cat /mnt/archive/etc/note", "stick\n")
	m.expect("volume create /mnt/archive/.volumes/data 10", "")
	m.stop()
	if got := image(t, "cat", path, "long"); got != strings.Repeat(line, 100) {
		t.Fatal(len(got))
	}
	if got := image(t, "check", path); got != "WFS2 OK, 2 files verified\n" {
		t.Fatal(got)
	}

	// It can also start again without anything.
	m, _ = bootCard(t, "base", usbStick(path)...)
	m.appears(mounted + "1012\n")
	formatSecondary(t, m, "usb", " erase")
	m.expect("ls /mnt/archive/", "(empty)\n")
	m.send("volume")
	if got := m.until(prompt); strings.Contains(got, "/mnt/archive/.volumes/data") || !strings.Contains(got, "\nfree   /mnt/archive/.volumes/  1014 of 1015 MiB\n") {
		t.Fatal(got)
	}
	m.expect("write /mnt/archive/note again", "")
	m.expect("volume create /mnt/archive/.volumes/data 10", "")
	m.stop()
	if got := image(t, "check", path); got != "WFS2 OK, 1 files verified\n" {
		t.Fatal(got)
	}
}

// A guest has a volume of the card and one of a USB disk. What it wrote there
// survives a loss of power.
func TestBoardUSBVolume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stick.img")
	usbImage(t, path, "1024")
	m, _ := bootCard(t, "default", usbStick(path)...)
	m.appears(mounted + "1014\n")
	free := m.free()
	m.expect("volume create root 4096", "") // the first is for Debian
	m.expect("volume create data 50", "")
	m.expect("volume create /mnt/archive/.volumes/data 50", "")
	m.expect("write both.vm guest=mola cpus=2 disk=root disk=data disk=/mnt/archive/.volumes/data autostart=on", "")
	m.expect("write other.vm guest=mola disk=/mnt/archive/.volumes/data", "")
	m.expect("write none.vm guest=mola disk=/mnt/other/.volumes/data", "")
	run := func(start string) {
		t.Helper()
		m.send(start)
		if got := m.until(prompt); !strings.Contains(got, "Started process 1.") {
			t.Fatal(got)
		}
		m.attach(1, linux)
	}
	run("start both")
	m.ask(linux, "cat /sys/block/vdc/size /sys/block/vdd/size", "102400\n102400\n")
	m.ask(linux, "echo on-card | dd of=/dev/vdc conv=fsync 2>/dev/null; echo on-stick | dd of=/dev/vdd conv=fsync 2>/dev/null", "")
	// Much at once, with requests of several sizes.
	m.ask(linux, "dd if=/dev/urandom of=/tmp/noise bs=1M count=20 2>/dev/null; dd if=/tmp/noise of=/dev/vdd bs=1M seek=5 conv=fsync 2>/dev/null; echo done", "\ndone\n")
	m.ask(linux, "echo 3 >/proc/sys/vm/drop_caches; dd if=/dev/vdd bs=1M skip=5 count=20 2>/dev/null | cmp - /tmp/noise && echo same", "\nsame\n")
	m.detach()
	m.expect("volume rm /mnt/archive/.volumes/data", "error: volume is in use\n")
	m.expect("disk format usb erase", "error: a guest uses the disk\n")
	m.expect("start other", "A disk of the configuration is in use.\n")
	m.expect("start none", "A disk of the configuration does not exist. See volume and disk.\n")
	m.drives(fromCard, "usb     1024 MiB, QEMU QEMU HARDDISK, Capybara's, used by both")
	m.expect("write /mnt/archive/note beside", "")
	m.expect("kill 1", "")
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}

	// The disk needs a moment after the start, and the guest waits for it.
	run("reboot")
	m.ask(linux, "head -c 8 /dev/vdc; echo; head -c 9 /dev/vdd; echo", "\non-card\n\non-stick\n")
	m.ask(linux, "echo synced | dd of=/dev/vdd bs=1M seek=40 conv=fsync 2>/dev/null", "")
	if err := m.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	m.cmd.Wait()
	out := filepath.Join(t.TempDir(), "volume")
	image(t, "export", path, "data", out)
	data, err := os.ReadFile(out)
	if err != nil || len(data) != 50<<20 || string(data[:8]) != "on-stick" || string(data[40<<20:40<<20+6]) != "synced" {
		t.Fatal("the volume lost data", len(data), err)
	}
	if got := image(t, "check", path); got != "WFS2 OK, 1 files verified\n" {
		t.Fatal(got)
	}
}

func usbPath(t *testing.T, list, slot string) string {
	t.Helper()
	lines := strings.Split(list, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, slot+" ") && i+1 < len(lines) {
			if path, ok := strings.CutPrefix(lines[i+1], "  USB port "); ok && strings.HasPrefix(path, "/dev/disk/by-path/usb-") {
				return path
			}
		}
	}
	t.Fatalf("no port for %s in %q", slot, list)
	return ""
}

// One guest gets a whole disk, and sees its partitions.
func TestBoardUSBWhole(t *testing.T) {
	path, locked := filepath.Join(t.TempDir(), "stick.img"), filepath.Join(t.TempDir(), "locked.img")
	unchanged := partitioned(t, path, 1<<30)
	partitioned(t, locked, 64<<20)
	m, _ := bootCard(t, "default", twoSticks(path, locked, ",read-only=on")...)
	m.appears("not Capybara's, see disk\n")
	m.send("disk")
	list := m.until(prompt)
	for !strings.Contains(list, " 64 MiB, QEMU") || !strings.Contains(list, " 1024 MiB, QEMU") {
		time.Sleep(500 * time.Millisecond)
		m.send("disk")
		list = m.until(prompt)
	}
	first, second := "usb", "usb2"
	if strings.Contains(list, "usb     64 MiB") {
		first, second = second, first
	}
	port := usbPath(t, list, first)
	other := usbPath(t, list, second)
	if port == other {
		t.Fatal(list)
	}
	m.expect("write twice.vm guest=mola disk="+first+" disk="+port, "")
	m.expect("start twice", "A disk of the configuration is there twice.\n")
	m.expect("write whole.vm guest=mola disk="+port+" disk="+other, "")
	m.expect("write thief.vm guest=mola disk="+first, "")
	m.expect("write volume.vm guest=mola disk=/mnt/"+first+"/.volumes/data", "")
	m.send("start whole")
	m.until("Started process 1.\n" + prompt)
	m.attach(1, linux)
	m.ask(linux, "cat /sys/block/vdb/size /sys/block/vdb/vdb1/start /sys/block/vdc/ro", "\n2097152\n2048\n1\n")
	m.ask(linux, "head -c 7 /dev/vdb1; echo; head -c 7 /dev/vdc1; echo", "\nkeep me\nkeep me\n")
	m.detach()
	unchanged()
	m.expect("start thief", "A disk of the configuration is in use.\n")
	m.expect("start volume", "A disk of the configuration does not exist. See volume and disk.\n")
	m.expect("disk format "+first+" erase", "error: a guest uses the disk\n")
	m.expect("disk format "+port+" erase", "error: a guest uses the disk\n")
	m.send("disk")
	if got := m.until(prompt); strings.Count(got, "not Capybara's, used by whole\n") != 2 {
		t.Fatal(got)
	}
	m.attach(1, linux)
	m.ask(linux, "echo changed | dd of=/dev/vdb1 bs=1M seek=1022 conv=fsync 2>/dev/null; echo changed | dd of=/dev/vdb1 seek=1 conv=fsync,notrunc 2>/dev/null", "")
	m.ask(linux, "echo changed 2>/dev/null >/dev/vdc1 || echo refused", "refused")
	m.send("exit")
	m.until(prompt)
	m.expect("disk format "+other+" erase", "error: the disk is write-protected\n")
	m.send("start thief")
	m.until("Started process 1.\n" + prompt)
	m.stop()
	data, err := os.ReadFile(path)
	if err != nil || string(data[1<<20+512:1<<20+519]) != "changed" || string(data[1023<<20:1023<<20+7]) != "changed" {
		t.Fatal("the data of the guest is not on the disk", err)
	}
}

// A disk goes while a guest writes to it, first behind the hub of the keyboard
// and then from a port of its own. Everything else continues, and the disk can
// come again.
func TestBoardUSBPull(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stick.img")
	usbImage(t, path, "1024")
	socket := controlSocket(t)
	ports, opts := usbPorts()
	opts = append(append(opts, usbNode("stick", path, "")...), "-qmp", "unix:"+socket+",server=on,wait=off",
		"-device", "usb-hub,"+ports[0], "-device", "usb-kbd,"+ports[0]+".1")
	var stick map[string]any
	plug := func(port string) {
		bus, port, _ := strings.Cut(strings.TrimPrefix(port, "bus="), ",port=")
		stick = map[string]any{"driver": "usb-storage", "id": "stick", "bus": bus, "port": port, "drive": "stick-data"}
	}
	plug(ports[0] + ".2")
	m, _ := bootCard(t, "default", opts...)
	command := control(t, socket)
	command("device_add", stick)
	m.appears(mounted + "1014\n")
	free := m.free()
	m.expect("volume create /mnt/archive/.volumes/data 500", "")
	m.expect("write /mnt/archive/note kept", "")
	m.expect("volume create root 4096", "")
	m.expect("write web.vm guest=mola disk=root disk=/mnt/archive/.volumes/data", "")
	typed := func() {
		t.Helper()
		for _, key := range []string{"m", "e", "m", "ret"} {
			command("send-key", map[string]any{"keys": []map[string]string{{"type": "qcode", "data": key}}, "hold-time": 30})
			time.Sleep(60 * time.Millisecond)
		}
		if got := m.until(prompt); !strings.HasPrefix(got, "mem\n") {
			t.Fatal(got)
		}
	}
	for round := range 2 {
		m.send("start web")
		m.until("Started process 1.\n" + prompt)
		m.attach(1, linux)
		if round != 0 {
			m.ask(linux, "head -c 6 /dev/vdc; echo", "\nsynced\n")
		}
		m.ask(linux, "echo synced | dd of=/dev/vdc conv=fsync 2>/dev/null", "")
		m.ask(linux, "(while dd if=/dev/zero of=/dev/vdc bs=1M seek=1 count=400 conv=fsync 2>/dev/null; do :; done; echo failed >/tmp/end) &", "")
		m.detach()
		// The keyboard and the shell work while the disk is busy.
		typed()
		m.expect("cat /mnt/archive/note", "kept\n")
		command("device_del", map[string]any{"id": "stick"})
		m.appears("USB disk usb: it is gone.\n")
		typed()
		m.expect("cat /mnt/archive/note", "error: no filesystem mounted\n")
		m.send("volume")
		if got := m.until(prompt); strings.Contains(got, "usb") {
			t.Fatal(got)
		}
		m.drives(fromCard)
		m.attach(1, linux)
		m.ask(linux, "until [ -e /tmp/end ]; do sleep 1; done; cat /tmp/end", "\nfailed\n")
		m.ask(linux, "dd if=/dev/vdc of=/dev/null bs=1M skip=450 count=1 2>/dev/null || echo unreadable", "\nunreadable\n")
		m.detach()
		time.Sleep(500 * time.Millisecond) // QEMU is done with the old one
		plug(ports[1])
		command("device_add", stick)
		m.appears("QEMU QEMU HARDDISK, WFS2 mounted, volumes 1015 MiB, free ")
		m.expect("cat /mnt/archive/note", "kept\n")
		// The guest from before does not get the disk back.
		m.attach(1, linux)
		m.ask(linux, "dd if=/dev/vdc of=/dev/null bs=1M skip=460 count=1 2>/dev/null || echo unreadable", "\nunreadable\n")
		m.detach()
		m.expect("kill 1", "")
	}
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.stop()
	if got := image(t, "check", path); got != "WFS2 OK, 1 files verified\n" {
		t.Fatal(got)
	}
}

// Without a card, the image of one also starts from a USB disk.
func TestBoardUSBMain(t *testing.T) {
	path, other := filepath.Join(t.TempDir(), "main.img"), filepath.Join(t.TempDir(), "other.img")
	if os.Getenv("TEST_BOARD") == "" {
		t.Skip("run make test-pi4 or test-pi5")
	}
	card(t, "base", path)
	if err := os.Truncate(path, 4<<30); err != nil {
		t.Fatal(err)
	}
	unchanged := foreignDrive(t, other, 64<<20)
	socket := controlSocket(t)
	m := boot(t, append(twoSticks(path, other, ""), "-qmp", "unix:"+socket+",server=on,wait=off")...)
	if got := m.until(prompt); !strings.Contains(got, "USB disk  /  WFS2 mounted, first start, volumes 3830 MiB, free 3829") {
		t.Fatal(got)
	}
	m.appears("64 MiB, QEMU QEMU HARDDISK, not Capybara's, see disk\n")
	alias := m.rootAlias()
	m.expect("write /note kept", "")
	m.expect("volume create data 20", "")
	m.send("reboot")
	if got := m.until(prompt); !strings.Contains(got, "USB disk  /  WFS2 mounted, volumes 3830 MiB, free 3828") {
		t.Fatal(got)
	}
	m.appears("not Capybara's, see disk\n")
	m.expect("cat note", "kept\n")
	m.expect("cat "+alias+"/note", "kept\n")
	m.send("disk")
	if got := m.until(prompt); !strings.Contains(got, "3839 MiB, QEMU QEMU HARDDISK, Capybara's disk, in use\n") {
		t.Fatal(got)
	}
	command := control(t, socket)
	command("device_del", map[string]any{"id": "stick"})
	m.appears("it is gone. Connect it again and restart.\n")
	m.expect("write note lost", "error: disk I/O failed\n")
	m.expect("volume create more 20", "error: disk I/O failed\n")
	m.stop()
	unchanged()
	if got := image(t, "cat", path, "note"); got != "kept" {
		t.Fatal(got)
	}
}

// Disks that Capybara cannot use get a message, and disturb nobody.
func TestBoardUSBProblems(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stick.img")
	unchanged := foreignDrive(t, path, 64<<20)
	ports, controller := usbPorts()
	for _, tc := range []struct {
		want string
		opts []string
	}{
		{"it does not have sectors of 512 bytes", []string{"-device", "usb-storage,drive=stick-data,logical_block_size=4096,physical_block_size=4096," + ports[0]}},
		{"it only knows the protocol UAS, which is not supported", []string{"-device", "usb-uas,id=uas," + ports[0], "-device", "scsi-hd,bus=uas.0,drive=stick-data"}},
	} {
		opts := append(append([]string{}, controller...), usbNode("stick", path, "")...)
		m, _ := bootCard(t, "base", append(opts, tc.opts...)...)
		m.appears("USB disk usb: " + tc.want + ".\n")
		m.drives(fromCard, "usb     not usable, "+tc.want)
		m.expect("disk format usb erase", "error: no such disk\n")
		m.expect("write note works", "")
		m.stop()
	}
	unchanged()
}

// Swap physical ports, rename a drive, and attach a byte-for-byte clone.
// A program may keep using the original UUID only while it is unambiguous.
func TestBoardMountIdentity(t *testing.T) {
	if os.Getenv("TEST_BOARD") == "" {
		t.Skip("run make test-pi5")
	}
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.img"), filepath.Join(dir, "b.img")
	usbImage(t, a, "32")
	usbImage(t, b, "32")
	diskTool(t, "label", b, "logs")
	id := strings.TrimSpace(diskTool(t, "uuid", a))
	second := strings.TrimSpace(diskTool(t, "uuid", b))
	if id == second || len(id) != 36 {
		t.Fatal(id, second)
	}
	root := "/mnt/by-uuid/" + id
	bootPair := func(first, other string) *machine {
		m, _ := bootCard(t, "base", twoSticks(first, other, "")...)
		m.appears("USB disk usb2: ")
		m.ask(prompt, "disk", "USB port ")
		return m
	}
	m := bootPair(a, b)
	m.expect("write /mnt/archive/hello from-a", "")
	m.expect("write /mnt/logs/hello from-b", "")
	m.expect("cat "+root+"/hello", "from-a\n")
	m.ask(prompt, "ls /mnt/by-uuid", id+"/")
	m.send("cd /mnt/archive")
	m.until("capybara:/mnt/archive> ")
	m.ask("capybara:/mnt/archive> ", "cat ../logs/hello", "from-b\n")
	m.send("cd")
	m.until(prompt)
	m.stop()

	m = bootPair(b, a)
	m.expect("cat /mnt/archive/hello", "from-a\n")
	m.expect("cat /mnt/logs/hello", "from-b\n")
	m.expect("cat "+root+"/hello", "from-a\n")
	m.send("disk")
	list := m.until(prompt)
	device := "usb"
	if strings.Index(list, id) > strings.Index(list, second) {
		device = "usb2"
	}
	m.expect("disk label "+device+" logs", "error: mount name already in use\n")
	m.ask(prompt, "disk label "+usbPath(t, list, device)+" renamed", "/mnt/renamed  UUID "+id)
	m.expect("cat /mnt/archive/hello", "error: no filesystem mounted\n")
	m.expect("cat /mnt/renamed/hello", "from-a\n")
	m.expect("cat "+root+"/hello", "from-a\n")
	const invalid = "error: select a prepared secondary disk with disk\n"
	m.expect("disk label / wrong", invalid)
	m.expect("disk label "+root+"/hello wrong", invalid)
	m.send("cd /mnt/renamed")
	m.until("capybara:/mnt/renamed> ")
	m.ask("capybara:/mnt/photos> ", "disk label "+root+" photos", "/mnt/photos  UUID "+id)
	m.ask("capybara:/mnt/photos> ", "cat hello", "from-a\n")
	m.ask("capybara:/mnt/renamed> ", "disk label /mnt/photos renamed", "/mnt/renamed  UUID "+id)
	m.send("cd")
	m.until(prompt)
	m.stop()

	data, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(b, data, 0600); err != nil {
		t.Fatal(err)
	}
	m = bootPair(a, b)
	m.ask(prompt, "disk", "duplicate UUID "+id)
	m.ask(prompt, "disk", "duplicate mount name renamed")
	m.expect("disk label "+root+" wrong", invalid)
	m.expect("disk label /mnt/renamed wrong", invalid)
	m.expect("cat "+root+"/hello", "error: no filesystem mounted\n")
	m.expect("cat /mnt/renamed/hello", "error: no filesystem mounted\n")
	m.stop()
	next := strings.TrimSpace(diskTool(t, "uuid", b, "new"))
	if len(next) != 36 || next == id {
		t.Fatal(next)
	}
	if got := strings.TrimSpace(diskTool(t, "label", b)); got != "renamed" {
		t.Fatal(got)
	}

	// The labels still collide. The UUIDs now distinguish the two
	// filesystems, including for writes and resolving the name conflict.
	clone := "/mnt/by-uuid/" + next
	port := freePort(t)
	forward := fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22", port)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", forward, 1))
	m = bootPair(b, a)
	m.ask(prompt, "disk", "duplicate mount name renamed")
	r := newHost(t, port)
	r.login(findPrint(m.choose(secret)))
	disks := func() string {
		t.Helper()
		got, err := r.command("disk --json", "")
		if err != nil || !strings.Contains(got, id) || !strings.Contains(got, next) || strings.Count(got, "/dev/disk/by-path/usb-") != 2 {
			t.Fatalf("disk --json: %v: %s", err, got)
		}
		return got
	}
	if got := disks(); strings.Count(got, "\"mount_conflict\":\"/mnt/renamed\"") != 2 {
		t.Fatal(got)
	}
	m.expect("cat /mnt/renamed/hello", "error: no filesystem mounted\n")
	m.expect("write "+clone+"/hello from-copy", "")
	m.expect("cat "+root+"/hello", "from-a\n")
	m.ask(prompt, "disk label "+clone+" copy", "/mnt/copy  UUID "+next)
	if got := disks(); strings.Contains(got, "mount_conflict") || !strings.Contains(got, "/mnt/copy") || !strings.Contains(got, "/mnt/renamed") {
		t.Fatal(got)
	}
	m.expect("cat /mnt/copy/hello", "from-copy\n")
	m.expect("cat /mnt/renamed/hello", "from-a\n")
	m.stop()
}
