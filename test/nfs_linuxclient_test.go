//go:build integration

package test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Run the real Linux NFS client in a second, disposable machine. The
// server and client can have different architectures. No host mounts.
func (m *machine) linuxNFS(port int, scenario string, replace func(), disks ...string) {
	t := m.t
	t.Helper()
	dir := os.Getenv("TEST_NFS_LINUX")
	qemu, console := "qemu-system-aarch64", "ttyAMA0"
	args := []string{"-machine", "virt,gic-version=3", "-cpu", "cortex-a76"}
	if runtime.GOARCH == "amd64" {
		qemu, console = "qemu-system-x86_64", "ttyS0"
		args = []string{"-machine", "q35", "-cpu", "max"}
	}
	boot := "console=" + console + " panic=-1 quiet -- " + strconv.Itoa(port) + " " + scenario
	args = append(args, "-smp", "2", "-m", "512", "-nodefaults", "-nographic", "-serial", "stdio", "-monitor", "none", "-no-reboot",
		"-kernel", filepath.Join(dir, "kernel"), "-initrd", filepath.Join(dir, "initrd"), "-append", strings.TrimSpace(boot+" "+strings.Join(disks, " ")),
		"-netdev", "user,id=net,ipv6=off", "-device", "virtio-net-pci,netdev=net")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, qemu, args...)
	serial, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	var log strings.Builder
	passed := false
	s := bufio.NewScanner(serial)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		log.WriteString(line + "\n")
		switch line {
		case "NFS-REPLACE":
			if replace == nil {
				t.Fatal("unexpected change requested", log.String())
			}
			replace()
			replace = nil
			if _, err := fmt.Fprintln(in, "ready"); err != nil {
				t.Fatal(err)
			}
		case "NFS-PASSED":
			passed = true
		}
	}
	if err := cmd.Wait(); err != nil || !passed || s.Err() != nil || replace != nil {
		t.Fatalf("Linux %s, exit %v, serial %v: %s\n%s", scenario, err, s.Err(), stderr.String(), log.String())
	}
}

func TestNFSLinux(t *testing.T) {
	if os.Getenv("TEST_NFS_LINUX") == "" {
		t.Skip("run make test-nfs")
	}
	port := nfsPort(t)
	path := filepath.Join(t.TempDir(), "main.img")
	image(t, "create", path, "1024")
	m := withDisk(t, path)
	m.choose(secret)
	m.expect("mkdir docs", "")
	m.expect("write docs/hello from-capybara", "")
	m.expect("mkdir other", "")
	m.expect("write other/hello replacement", "")
	m.startNFS()
	m.ask(prompt, "nfs add / 10.0.3.0/24", "/  /  10.0.3.0/24")
	m.ask(prompt, "nfs add secret /other 10.0.3.0/24", "/secret  /other")
	m.ask(prompt, "nfs add docs /docs 10.0.2.0/24", "/docs  /docs")
	m.linuxNFS(port, "named", func() {
		m.ask(prompt, "nfs remove docs", "/secret")
		m.ask(prompt, "nfs add docs /other 10.0.2.2", "/docs  /other")
	})
	m.expect("cat docs/result", "from-linux\n")
	m.ask(prompt, "nfs remove docs", "/secret")
	m.ask(prompt, "nfs remove /", "/secret")
	m.ask(prompt, "nfs add alias /docs 10.0.2.2", "/alias  /docs")
	m.ask(prompt, "nfs add / / *", "/  /  *  read-write")
	// Generate the web console's keys while the whole host is shared.
	m.send("web on")
	m.until(prompt)
	waitCommand(t, m, "web", "https://")
	m.linuxNFS(port, "root", nil)
	m.expect("cat result", "at-root\n")
	m.expect("nfs off", "NFS is off.\n")
	m.ask(prompt, "web", "https://")
	m.expect("web off", "The web console is off. Start it with web on.\n")
	m.stop()
	m = withDisk(t, path)
	m.expect("cat result", "at-root\n")
	m.expect("cat docs/result", "from-linux\n")
	m.expect("nfs", "NFS is off. Use nfs on to start.\n")
	m.stop()
}

func TestBoardNFSMedia(t *testing.T) {
	if os.Getenv("TEST_NFS_LINUX") == "" || !strings.Contains(os.Getenv("QEMUFLAGS"), "-machine q35") {
		t.Skip("run make test-nfs PLATFORM=pc")
	}
	port := nfsPort(t)
	main := filepath.Join(t.TempDir(), "main.img")
	image(t, "create", main, "1024")
	stick := mixedUSB(t)
	m, _ := bootPC(t, join(sataDisk(0, main, ""), usbNode("stick", stick, ""), []string{
		"-device", "qemu-xhci,id=bus", "-device", "usb-storage,drive=stick-data,bus=bus.0"})...)
	m.appears("exFAT mounted at /mnt/SHARE")
	m.send("disk")
	drives := m.until(prompt)
	ids := map[string]string{}
	for _, line := range strings.Split(drives, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 5 && fields[len(fields)-2] == "UUID" {
			ids[fields[0]] = fields[len(fields)-1]
		}
	}
	var disks []string
	for _, kind := range []string{"exFAT", "NTFS", "ext4", "APFS"} {
		if ids[kind] == "" {
			t.Fatalf("missing %s in %q", kind, drives)
		}
		disks = append(disks, ids[kind])
	}
	m.startNFS()
	m.ask(prompt, "nfs add / *", "/  /  *  read-write")
	mac := "/mnt/by-uuid/" + ids["APFS"]
	m.ask(prompt, "nfs add mac "+mac+" 10.0.2.2", "/mac  "+mac)
	m.linuxNFS(port, "media", func() {
		m.expect("disk unmount usb", "usb unmounted\n")
		m.ask(prompt, "disk mount usb", "/mnt/SHARE")
		m.ask(prompt, "nfs", "/mac  "+mac+"  10.0.2.2  stale")
	}, disks...)
	for _, id := range disks {
		m.expect("cat /mnt/by-uuid/"+id+"/result", "from-linux\n")
	}
	m.expect("nfs off", "NFS is off.\n")
	m.stop()
	// Preserve just the four partitions in the disposable client build
	// directory for independent, offline filesystem checks.
	f, err := os.Open(stick)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var mbr [512]byte
	if _, err := io.ReadFull(f, mbr[:]); err != nil {
		t.Fatal(err)
	}
	for i, kind := range []string{"exfat", "ntfs", "ext4", "apfs"} {
		entry := mbr[446+i*16:]
		off := int64(binary.LittleEndian.Uint32(entry[8:])) * 512
		size := int64(binary.LittleEndian.Uint32(entry[12:])) * 512
		out, err := os.OpenFile(filepath.Join(os.Getenv("TEST_NFS_LINUX"), kind+".img"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.CopyN(out, io.NewSectionReader(f, off, size), size)
		if e := out.Close(); e != nil {
			t.Fatal(e)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestBoardNFSLargeDirectory(t *testing.T) {
	if os.Getenv("TEST_NFS_LINUX") == "" || !strings.Contains(os.Getenv("QEMUFLAGS"), "-machine q35") {
		t.Skip("run make test-nfs PLATFORM=pc")
	}
	port := nfsPort(t)
	main := filepath.Join(t.TempDir(), "main.img")
	image(t, "create", main, "1024")
	path, key, names := largeDirectoryUSB(t)
	m, _ := bootPC(t, join(sataDisk(0, main, ""), usbNode("stick", path, ""), []string{
		"-device", "qemu-xhci,id=bus", "-device", "usb-storage,drive=stick-data,bus=bus.0"})...)
	m.appears("exFAT mounted at /mnt/STICK")
	before := m.free()
	m.startNFS()
	m.ask(prompt, "nfs add files "+key+"/many 10.0.2.2", "/files  "+key+"/many  10.0.2.2  read-write")
	m.linuxNFS(port, "large", nil, strconv.Itoa(len(names)))
	m.ask(prompt, "nfs remove files", "No exports.")
	m.expect("disk unmount usb", "usb unmounted\n")
	m.ask(prompt, "disk mount usb ro", "/mnt/STICK")
	m.ask(prompt, "nfs add files /mnt/STICK/many *", "/files  /mnt/STICK/many  *  read-only")
	m.linuxNFS(port, "readonly", nil)
	m.expect("nfs off", "NFS is off.\n")
	if after := m.free(); after+1024 < before {
		t.Fatalf("NFS leaked memory, %d KiB before and %d KiB after", before, after)
	}
	m.stop()
}
