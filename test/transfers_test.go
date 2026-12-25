//go:build integration

package test

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/status"
	"golang.org/x/crypto/ssh"
)

// Disk transfers are byte streams over an SSH exec channel. In particular,
// neither a broken connection nor an invalid gzip trailer may publish a disk.
func TestVolumeTransfers(t *testing.T) {
	if os.Getenv("NETWORK") != "on" {
		t.Skip("run make test-management")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "1024")
	port := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22", port), 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	h := newHost(t, port)
	h.login(findPrint(m.choose(secret)))
	alias := m.rootAlias() + "/.volumes/"
	start := m.space()
	get := func(command string) []byte {
		t.Helper()
		var b bytes.Buffer
		if err := h.exec(command, nil, &b); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
		return b.Bytes()
	}
	put := func(command string, b []byte) {
		t.Helper()
		if err := h.exec(command, bytes.NewReader(b), io.Discard); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	raw := make([]byte, 5<<20)
	copy(raw[514:], "nonzero first chunk")
	copy(raw[4<<20:], "end\x00\r\n\xff")
	size := 4<<20 + 7 // partial sector and partial MiB
	junk := bytes.Repeat([]byte("junk"), len(raw)/4)
	put(fmt.Sprint("volume import junk ", len(junk)), junk)
	h.run("volume rm junk")
	put(fmt.Sprint("volume import "+alias+"data ", size), raw[:size])
	if got := get("volume export /.volumes/data"); !bytes.Equal(got, raw) {
		t.Fatalf("raw disk differs, %d bytes", len(got))
	}
	packed := get("volume export " + alias + "data --gzip --clone")
	z, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(z); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("gzip snapshot differs, %d bytes: %v", len(got), err)
	}
	z.Close()
	put("volume import back --gzip", packed)
	if got := get("volume export back"); !bytes.Equal(got, raw) {
		t.Fatalf("restored disk differs, %d bytes", len(got))
	}
	// Program volumes preserve the exact size.
	put("image import program 517", raw[:517])
	if got := get("volume export program"); !bytes.Equal(got, raw[:517]) {
		t.Fatalf("program differs, %d bytes", len(got))
	}
	h.run("volume rm program")
	h.run("volume rm back")
	before := m.space()
	damaged := bytes.Clone(packed)
	damaged[len(damaged)-8] ^= 1
	for _, c := range []struct {
		line string
		body []byte
	}{
		{"volume import data 4", junk[:4]},
		{"volume import bad 1000000", junk[:700000]},
		{"volume import bad 4", junk[:5]},
		{"volume import bad --gzip", damaged},
		{"volume import bad 1234 --gzip", packed},
		{"volume import bad --gzip", packed[:len(packed)-1]},
		{"volume import bad 0", nil},
		{"image import bad 10", junk[:5]},
		{"volume export .files", nil},
		{"volume export /mnt/missing/.volumes/bad", nil},
		{"volume export missing", nil},
	} {
		if err := h.exec(c.line, bytes.NewReader(c.body), io.Discard); err == nil {
			t.Fatal("accepted", c.line)
		}
		if n := m.space(); n != before {
			t.Fatalf("%s left %d MiB free, had %d", c.line, n, before)
		}
	}
	if got := get("volume export data"); !bytes.Equal(got, raw) {
		t.Fatal("failed import overwrote data")
	}
	// Do not send or receive binary data on a PTY.
	s, err := h.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RequestPty("xterm", 24, 80, ssh.TerminalModes{}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Output("volume export data"); err == nil || len(got) != 0 {
		t.Fatalf("export on a PTY: %d bytes, %v", len(got), err)
	}
	s.Close()

	// Block two channels, one in each direction. Other clients must be
	// able to use the machine and neither temporary volume can be listed.
	down, err := h.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	output, err := down.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := down.Start("volume export data --clone"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(io.Discard, output, 1024); err != nil {
		t.Fatal(err)
	}
	up, err := h.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	input, err := up.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := up.Start("volume import interrupted 8388608"); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Write(junk[:1<<20]); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); ; {
		got := h.run("volume --json")
		if strings.Contains(got, "interrupted") || strings.Count(got, "\"name\":") != 1 {
			t.Fatal(got)
		}
		if m.space() < before-2 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("both transfers should be in progress", got)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := h.command("volume create interrupted 1", ""); err == nil {
		t.Fatal("created a volume reserved for an upload")
	}
	down.Close()
	up.Close()
	for end := time.Now().Add(10 * time.Second); ; {
		if n := m.space(); n == before {
			break
		} else if time.Now().After(end) {
			t.Fatalf("cancellation leaked space, %d MiB of %d free", n, before)
		}
		time.Sleep(50 * time.Millisecond)
	}
	h.run("volume create interrupted 1")
	h.run("volume rm interrupted")
	h.run("volume rm data")
	if n := m.space(); n != start {
		t.Fatalf("%d MiB free, %d before", n, start)
	}
	m.stop()
}

// A client can hold the descriptor of an upload on a USB disk long after
// unplugging it. Its last writes and close must never land in a later upload.
func TestBoardUSBTransfer(t *testing.T) {
	if os.Getenv("TEST_BOARD") == "" {
		t.Skip("run make test-pi4 or test-pi5")
	}
	path := filepath.Join(t.TempDir(), "stick.img")
	usbImage(t, path, "1024")
	socket := controlSocket(t)
	ports, opts := usbPorts()
	opts = append(append(opts, usbNode("stick", path, "")...), "-qmp", "unix:"+socket+",server=on,wait=off")
	port := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22", port), 1))
	m, _ := bootCard(t, "base", opts...)
	q := control(t, socket)
	plug := func(usb string) {
		t.Helper()
		bus, slot, _ := strings.Cut(strings.TrimPrefix(usb, "bus="), ",port=")
		q("device_add", map[string]any{"id": "stick", "driver": "usb-storage", "bus": bus, "port": slot, "drive": "stick-data"})
		m.appears(mounted + "1014\n")
	}
	plug(ports[0])
	h := newHost(t, port)
	h.login(findPrint(m.choose(secret)))
	free := func(mount string) uint64 {
		t.Helper()
		var disks []status.DiskVolumes
		if err := json.Unmarshal([]byte(h.run("volume --json")), &disks); err != nil {
			t.Fatal(err)
		}
		for _, d := range disks {
			if d.Mount == mount {
				return d.Free
			}
		}
		t.Fatalf("no %s in %+v", mount, disks)
		return 0
	}
	open := func(mount, name string, b byte) func() error {
		t.Helper()
		before := free(mount)
		s, err := h.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		in, err := s.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Start("volume import " + name + " 2097152"); err != nil {
			t.Fatal(err)
		}
		data := bytes.Repeat([]byte{b}, 1<<20)
		if _, err = in.Write(data); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(20 * time.Second); free(mount)+2<<20 > before; {
			if time.Now().After(end) {
				t.Fatalf("no allocation on %s", mount)
			}
			time.Sleep(100 * time.Millisecond)
		}
		return func() error {
			in.Write(data)
			in.Close()
			return s.Wait()
		}
	}
	old := open("/mnt/archive", "/mnt/archive/.volumes/interrupted", 'x')
	q("device_del", map[string]any{"id": "stick"})
	m.appears("USB disk usb: it is gone.\n")
	current := open("/", "safe", 'y')
	if err := old(); err == nil {
		t.Fatal("old USB upload succeeded after the disk was pulled")
	}
	if err := current(); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := h.exec("volume export safe", nil, &got); err != nil || !bytes.Equal(got.Bytes(), bytes.Repeat([]byte{'y'}, 2<<20)) {
		t.Fatalf("the main disk upload changed: %d bytes, %v", got.Len(), err)
	}
	plug(ports[1])
	if out := h.run("volume --json"); strings.Contains(out, "interrupted") {
		t.Fatal(out)
	}
	h.run("volume create /mnt/archive/.volumes/interrupted 1")
	m.stop()
}
