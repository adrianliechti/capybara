//go:build integration

package test

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/media/testdata"
	"github.com/adrianliechti/capybara/internal/status"
)

// One emulated USB device with four independently formatted partitions. Give
// exFAT a unique label and leave the other three deliberately ambiguous.
func mixedUSB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stick.img")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var mbr [512]byte
	mbr[510], mbr[511] = 0x55, 0xaa
	at := uint32(2048)
	zeros := make([]byte, 4096)
	for i, kind := range []string{"exFAT", "NTFS", "ext4", "APFS"} {
		b := mediaimage.Read(t, kind)
		e := mbr[446+i*16:]
		e[4] = []byte{7, 7, 0x83, 0xaf}[i]
		binary.LittleEndian.PutUint32(e[8:], at)
		binary.LittleEndian.PutUint32(e[12:], uint32(len(b)/512))
		if i == 0 {
			name := []byte{'S', 0, 'T', 0, 'I', 0, 'C', 0, 'K', 0}
			j := bytes.Index(b, name)
			if j < 2 || b[j-2] != 0x83 {
				t.Fatal("exFAT label not found")
			}
			copy(b[j:], []byte{'S', 0, 'H', 0, 'A', 0, 'R', 0, 'E', 0})
		}
		for j := 0; j < len(b); j += 4096 {
			data := b[j : j+4096]
			if !bytes.Equal(data, zeros) {
				if _, err := file.WriteAt(data, int64(at)*512+int64(j)); err != nil {
					t.Fatal(err)
				}
			}
		}
		at += uint32(len(b) / 512)
	}
	if err := file.Truncate(int64(at) * 512); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt(mbr[:], 0); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBoardExternalFiles(t *testing.T) {
	pc := strings.Contains(os.Getenv("QEMUFLAGS"), "-machine q35")
	if !pc && os.Getenv("TEST_BOARD") == "" {
		t.Skip("needs a PC or Raspberry Pi USB controller")
	}
	path := mixedUSB(t)
	var m *machine
	if pc {
		main := filepath.Join(t.TempDir(), "main.img")
		image(t, "create", main, "1024")
		m, _ = bootPC(t, join(sataDisk(0, main, ""), usbNode("stick", path, ""), []string{
			"-device", "qemu-xhci,id=bus", "-device", "usb-storage,drive=stick-data,bus=bus.0"})...)
	} else {
		m, _ = bootCard(t, "base", usbStick(path)...)
	}
	m.appears("exFAT mounted at /mnt/SHARE")
	m.expect("ls /mnt", "by-uuid/\nSHARE/\n")
	m.expect("ls /mnt/STICK", "error: no filesystem mounted\n")
	m.expect("disk format usb erase", "error: unmount external filesystems before formatting\n")
	m.send("disk")
	lines := m.until(prompt)
	paths := map[string]string{}
	for _, line := range strings.Split(lines, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[len(fields)-2] != "UUID" {
			continue
		}
		paths[fields[0]] = "/mnt/by-uuid/" + fields[len(fields)-1]
	}
	for _, kind := range []string{"exFAT", "NTFS", "ext4", "APFS"} {
		if paths[kind] == "" {
			t.Fatalf("missing %s in %q", kind, lines)
		}
		// Exercise discovery before the explicit mount below requests
		// writes for every format, including APFS.
		if kind != "APFS" {
			m.expect("write "+paths[kind]+"/discovery "+kind, "")
		}
	}
	m.expect("disk test / 1", "usage: disk test /mnt/NAME [MIB], up to 64 or 4 for APFS\n")
	m.expect("disk test ram / 5", "usage: disk test ram / or /mnt/NAME [MIB], up to 4\n")
	m.expect("write /.capybara-disk-test live", "")
	checkFileRAM(t, m, "WFS2", "/")
	m.expect("cat /.capybara-disk-test", "live\n")
	m.expect("rm /.capybara-disk-test", "")
	m.expect("cat "+paths["APFS"]+"/docs/hello.txt", "from the Mac\n")
	m.expect("cat \""+paths["APFS"]+"/File With Spaces.txt\"", "APFS file\n")
	m.expect("write "+paths["APFS"]+"/test x", "error: filesystem is read-only\n")
	m.expect("disk test "+paths["APFS"]+" 5", "usage: disk test /mnt/NAME [MIB], up to 64 or 4 for APFS\n")
	m.expect("disk test "+paths["APFS"]+" 1", "APFS  1 MiB, one request at a time\nerror: filesystem is read-only\n")
	m.expect("disk test ram "+paths["APFS"]+" 5", "usage: disk test ram / or /mnt/NAME [MIB], up to 4\n")
	// Run against a read-only source before opting into APFS writes.
	m.send("disk test ram " + paths["APFS"] + " 1")
	ram := m.until(prompt)
	if !strings.Contains(ram, "verified in RAM") || strings.Contains(ram, "device requests") {
		t.Fatalf("read-only RAM test: %q", ram)
	}
	m.expect("write "+paths["APFS"]+"/test x", "error: filesystem is read-only\n")
	m.expect("write /mnt/SHARE/.capybara-disk-test keep", "")
	m.expect("disk test /mnt/SHARE", "exFAT  4 MiB, one request at a time\nerror: the test needs the name .capybara-disk-test\n")
	m.expect("disk test ram /mnt/SHARE", "exFAT  4 MiB, one request at a time\nRAM copy, source unchanged\nerror: the test needs the name .capybara-disk-test\n")
	m.expect("cat /mnt/SHARE/.capybara-disk-test", "keep\n")
	m.expect("rm /mnt/SHARE/.capybara-disk-test", "")
	m.expect("disk unmount usb", "usb unmounted\n")
	m.ask(prompt, "disk mount usb", "/mnt/SHARE")
	for _, kind := range []string{"exFAT", "NTFS", "ext4", "APFS"} {
		root := paths[kind]
		if kind == "exFAT" {
			root = "/mnt/SHARE"
		}
		if kind != "APFS" {
			m.expect("cat "+root+"/discovery", kind+"\n")
			m.expect("rm "+root+"/discovery", "")
		}
		m.expect("mkdir "+root+"/inbox", "")
		m.expect("write \""+root+"/inbox/my file\" testing", "")
		m.expect("append \""+root+"/inbox/my file\"  "+kind, "")
		m.expect("mv \""+root+"/inbox/my file\" "+root+"/message", "")
		m.expect("rm "+root+"/inbox", "")
		m.expect("cat "+paths[kind]+"/message", "testing "+kind+"\n")
		if os.Getenv("TEST_MEDIA_BENCH") != "" {
			checkFileRAM(t, m, kind, root)
			m.send("disk test " + root + " 4")
			result := m.until(prompt)
			t.Logf("%s USB\n%s", kind, result)
			if strings.Count(result, "device requests") != 4 || strings.Count(result, "% flushing") != 4 {
				t.Fatal("expected a device profile for each phase")
			}
			for _, line := range []string{"sequential read  64 x 64 KiB", "sequential write  64 x 64 KiB", "random read  256 x 4 KiB", "random write  256 x 4 KiB", "verified, test file removed"} {
				if !strings.Contains(result, line) {
					t.Fatalf("missing %q", line)
				}
			}
		}
	}
	m.expect("mv /mnt/SHARE/message /oops", "error: it is on another disk\n")
	m.expect("disk unmount usb", "usb unmounted\n")
	m.expect("cat /mnt/SHARE/message", "error: no filesystem mounted\n")
	m.ask(prompt, "disk mount usb ro", "read-only")
	for _, kind := range []string{"exFAT", "NTFS", "ext4", "APFS"} {
		m.expect("cat "+paths[kind]+"/message", "testing "+kind+"\n")
		m.expect("rm "+paths[kind]+"/message", "error: filesystem is read-only\n")
	}
	m.stop()
}

func TestBoardExternal4K(t *testing.T) {
	pc := strings.Contains(os.Getenv("QEMUFLAGS"), "-machine q35")
	if !pc && os.Getenv("TEST_BOARD") == "" {
		t.Skip("needs a PC or Raspberry Pi USB controller")
	}
	for _, kind := range []string{"exfat-4k", "APFS"} {
		t.Run(kind, func(t *testing.T) { testBoardExternal4K(t, pc, kind) })
	}
}

func testBoardExternal4K(t *testing.T, pc bool, kind string) {
	const sector = 4096
	const start = 256
	path := filepath.Join(t.TempDir(), "4kn.img")
	data := mediaimage.Read(t, kind)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	var mbr [sector]byte
	mbr[450], mbr[510], mbr[511] = 7, 0x55, 0xaa
	if kind == "APFS" {
		mbr[450] = 0xaf
	}
	binary.LittleEndian.PutUint32(mbr[454:], start)
	binary.LittleEndian.PutUint32(mbr[458:], uint32(len(data)/sector))
	if _, err := f.Write(mbr[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(data, start*sector); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	ports, controller := usbPorts()
	if pc {
		ports[0], controller = "bus=bus.0", []string{"-device", "qemu-xhci,id=bus"}
	}
	opts := join(controller, usbNode("stick", path, ""), []string{"-device",
		"usb-storage,drive=stick-data,logical_block_size=4096,physical_block_size=4096," + ports[0]})
	var m *machine
	if pc {
		main := filepath.Join(t.TempDir(), "main.img")
		image(t, "create", main, "1024")
		m, _ = bootPC(t, join(sataDisk(0, main, ""), opts)...)
	} else {
		m, _ = bootCard(t, "base", opts...)
	}
	if kind == "APFS" {
		m.appears("APFS mounted read-only at /mnt/STICK")
		m.expect("write /mnt/STICK/f x", "error: filesystem is read-only\n")
		m.expect("disk unmount usb", "usb unmounted\n")
		m.ask(prompt, "disk mount usb", "/mnt/STICK")
		m.expect("append /mnt/STICK/docs/hello.txt  again", "")
	} else {
		m.appears("exFAT mounted at /mnt/STICK")
	}
	m.expect("write /mnt/STICK/f first", "")
	m.expect("append /mnt/STICK/f  second", "")
	m.expect("disk unmount usb", "usb unmounted\n")
	m.ask(prompt, "disk mount usb", "/mnt/STICK")
	m.expect("cat /mnt/STICK/f", "first second\n")
	if kind == "APFS" {
		m.expect("cat /mnt/STICK/docs/hello.txt", "from the Mac again\n")
		m.expect("cat \"/mnt/STICK/File With Spaces.txt\"", "APFS file\n")
	}
	m.stop()
	got, err := os.ReadFile(path)
	if err != nil || len(got) != start*sector+len(data) || !bytes.Equal(got[:sector], mbr[:]) ||
		!bytes.Equal(got[start*sector+512:(start+1)*sector], data[512:sector]) {
		t.Fatal("damaged adjacent bytes on a 4K drive", err)
	}
}

// Exercise the management service, including its ABI with the kernel.
// Files are bigger than a single transaction and the names exceed WFS2's
// limit. The client must be able to use the exact names it enumerates.
func TestSSHExternalFiles(t *testing.T) {
	if os.Getenv("NETWORK") != "on" || os.Getenv("TEST_GUEST") != "timmy" || !strings.Contains(os.Getenv("QEMUFLAGS"), "-machine q35") {
		t.Skip("run make PLATFORM=pc test-ssh")
	}
	main := filepath.Join(t.TempDir(), "main.img")
	defaultDisk(t, main)
	port := freePort(t)
	forward := fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22", port)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", forward, 1))
	socket := controlSocket(t)
	m, _ := bootPC(t, join(sataDisk(0, main, ""), usbNode("stick", mixedUSB(t), ""), usbNode("clone", mixedUSB(t), ""), []string{
		"-qmp", "unix:" + socket + ",server=on,wait=off",
		"-device", "qemu-xhci,id=bus", "-device", "usb-storage,id=stick,drive=stick-data,bus=bus.0,port=1"})...)
	m.appears("exFAT mounted at /mnt/SHARE")
	h := newHost(t, port)
	h.login(findPrint(m.choose(secret)))
	var drives []status.Drive
	out := h.run("disk --json")
	if err := json.Unmarshal([]byte(out), &drives); err != nil {
		t.Fatalf("disk --json: %v, %q", err, out)
	}
	paths := map[string]string{}
	for _, drive := range drives {
		for _, v := range drive.Filesystems {
			if v.FirstSector == 0 || v.Bytes == 0 || v.UUID == "" || v.DuplicateUUID || v.Damaged || v.ReadOnly != (v.System == "APFS") {
				t.Fatalf("bad filesystem status: %+v", v)
			}
			if v.System == "exFAT" {
				if v.Mount != "/mnt/SHARE" || v.MountConflict != "" {
					t.Fatal(v)
				}
			} else if v.Mount != "" || v.MountConflict != "/mnt/STICK" {
				t.Fatal(v)
			}
			paths[v.System] = "/mnt/by-uuid/" + v.UUID
		}
	}
	if len(paths) != 4 {
		t.Fatalf("missing filesystems: %s", out)
	}
	c := h.transfer()
	defer c.Close()
	read := func(path string, want []byte) {
		t.Helper()
		f, err := c.Open(path)
		if err != nil {
			t.Fatal(path, err)
		}
		got, err := io.ReadAll(f)
		closeErr := f.Close()
		if err != nil || closeErr != nil || !bytes.Equal(got, want) {
			t.Fatalf("reading %q: %v, close %v, got %d bytes, expected %d", path, err, closeErr, len(got), len(want))
		}
	}
	read(paths["APFS"]+"/docs/hello.txt", []byte("from the Mac"))
	if err := c.Remove(paths["APFS"] + "/docs/hello.txt"); err == nil {
		t.Fatal("removed a read-only file")
	}
	h.run("disk unmount usb")
	h.run("disk mount usb")
	data := make([]byte, (1<<20)+113)
	for i := range data {
		data[i] = byte(i*17 ^ i>>9 ^ i>>15)
	}
	for _, kind := range []string{"exFAT", "NTFS", "ext4", "APFS"} {
		root := paths[kind]
		space, err := c.StatVFS(root)
		if err != nil || space.Blocks < space.Bfree || space.Bfree == 0 || space.Namemax != 255 {
			t.Fatalf("%s statvfs: %+v %v", kind, space, err)
		}
		dir := root + "/upload 🚀"
		name := strings.Repeat("Zürich ", 12) + "🐾.bin"
		if kind == "APFS" {
			dir = root + "/upload"
			name = strings.Repeat("Zurich ", 12) + "test.bin"
		}
		if err := c.Mkdir(dir); err != nil {
			t.Fatal(kind, err)
		}
		path := dir + "/" + name
		h.put(path, strings.NewReader("replace me"))
		h.put(path, bytes.NewReader(data))
		files, err := c.ReadDir(dir)
		if err != nil || len(files) != 1 || files[0].Name() != name || files[0].Size() != int64(len(data)) {
			t.Fatalf("listing %s: %v %v", kind, files, err)
		}
		if err := c.PosixRename(path, "/elsewhere"); err == nil {
			t.Fatal("renamed across devices")
		}
		read(path, data)
		when := time.Date(2044, 2, 29, 12, 31, 17, 0, time.UTC)
		if err := c.Chtimes(path, when, when); err != nil {
			t.Fatal(kind, "setting time", err)
		}
		info, err := c.Stat(path)
		if err != nil || !info.ModTime().Equal(when) {
			t.Fatal(kind, "wrong modification time", info, err)
		}
		if err := c.Truncate(path, 379); err != nil {
			t.Fatal(kind, err)
		}
		read(path, data[:379])
		if err := c.Remove(path); err != nil {
			t.Fatal(kind, err)
		}
		if err := c.RemoveDirectory(dir); err != nil {
			t.Fatal(kind, err)
		}
	}
	// Send concurrent packets through the actual SFTP worker pool.
	// Verify both the upload and the random updates after a cold mount.
	stream := paths["APFS"] + "/pipelined.bin"
	model := make([]byte, (2<<20)+113)
	for i := range model {
		model[i] = byte(i*83 ^ i>>9 ^ i>>16)
	}
	rounds := 1
	if os.Getenv("TEST_MEDIA_BENCH") != "" {
		rounds = 3
	}
	for pass := range rounds {
		f, err := c.OpenFile(stream, os.O_CREATE|os.O_RDWR|os.O_TRUNC)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		n, err := f.ReadFromWithConcurrency(bytes.NewReader(model), 8)
		duration := time.Since(start)
		if err != nil || n != int64(len(model)) {
			t.Fatalf("APFS upload: %d %v", n, err)
		}
		const pages = 128
		done := make(chan error, 8)
		start = time.Now()
		for i := 0; i < pages; i += 8 {
			for j := i; j < i+8; j++ {
				off := (j*79 + 19) % 512 * 4096
				b := model[off : off+4096]
				for k := range b {
					b[k] ^= byte(j + pass + 1)
				}
				go func() {
					n, err := f.WriteAt(b, int64(off))
					if err == nil && n != len(b) {
						err = io.ErrShortWrite
					}
					done <- err
				}()
			}
			for range 8 {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
		}
		random := time.Since(start)
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
		if os.Getenv("TEST_MEDIA_BENCH") != "" {
			t.Logf("SFTP APFS upload %.3f MB/s, random %.3f MB/s", float64(n)/duration.Seconds()/1e6, float64(pages*4096)/random.Seconds()/1e6)
		}
		h.run("disk unmount usb")
		h.run("disk mount usb")
		read(stream, model)
		if err = c.Remove(stream); err != nil {
			t.Fatal(err)
		}
	}
	// Keep an open file while swapping in a clone. Neither the label nor
	// the UUID can disambiguate those two mount lifetimes.
	path := "/mnt/SHARE/swap"
	stale, err := c.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL)
	if err != nil {
		t.Fatal(err)
	}
	defer stale.Close()
	if _, err := stale.WriteAt([]byte("first disk"), 0); err != nil {
		t.Fatal(err)
	}
	q := control(t, socket)
	q("device_del", map[string]any{"id": "stick"})
	m.appears("USB disk usb: it is gone.\n")
	if _, err := stale.WriteAt([]byte("gone"), 0); err == nil {
		t.Fatal("wrote to detached drive")
	}
	q("device_add", map[string]any{"driver": "usb-storage", "id": "replacement", "bus": "bus.0", "port": "2", "drive": "clone-data"})
	m.appears("exFAT mounted at /mnt/SHARE")
	h.put(path, strings.NewReader("different disk"))
	if _, err := stale.WriteAt([]byte("corrupt"), 0); err == nil {
		t.Fatal("old file descriptor wrote to replacement")
	}
	if _, err := stale.ReadAt(make([]byte, 1), 0); err == nil {
		t.Fatal("old file descriptor read from replacement")
	}
	read(path, []byte("different disk"))
	h.disconnect()
	m.stop()
}

func checkFileRAM(t *testing.T, m *machine, kind, root string) {
	t.Helper()
	m.send("disk test ram " + root + " 4")
	memory := m.until(prompt)
	t.Logf("%s RAM\n%s", kind, memory)
	for _, line := range []string{"sequential read  64 x 64 KiB", "sequential write  64 x 64 KiB", "random read  256 x 4 KiB", "random write  256 x 4 KiB", "verified in RAM"} {
		if !strings.Contains(memory, line) || strings.Contains(memory, "device requests") || !strings.Contains(memory, kind+"  4 MiB") {
			t.Fatalf("RAM benchmark missing %q or included device requests", line)
		}
	}
}

// Standard virt and microvm exercise the same test as the board images.
// A virtual x86 CPU may offer AVX but no carryless multiply.
func TestNativeRAMFiles(t *testing.T) {
	flags := os.Getenv("QEMUFLAGS")
	if strings.Contains(flags, "-machine q35") || os.Getenv("TEST_BOARD") != "" {
		t.Skip("covered by the external disk boot")
	}
	path := filepath.Join(t.TempDir(), "native.img")
	image(t, "create", path, "64")
	run := func(t *testing.T) {
		m := withDisk(t, path)
		checkFileRAM(t, m, "WFS2", "/")
		m.stop()
	}
	t.Run("default", run)
	if os.Getenv("TEST_ARCH") == "amd64" && strings.Contains(flags, "-cpu max ") {
		for _, cpu := range []struct{ name, model string }{
			{"no-pclmul", "max,-pclmulqdq"},
			{"avx1", "SandyBridge"},
			{"no-avx", "Nehalem"},
		} {
			t.Run(cpu.name, func(t *testing.T) {
				t.Setenv("QEMUFLAGS", strings.Replace(flags, "-cpu max ", "-cpu "+cpu.model+" ", 1))
				run(t)
			})
		}
	}
}
