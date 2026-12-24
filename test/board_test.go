//go:build integration

package test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func card(t *testing.T, name, path string) {
	t.Helper()
	copyImage(t, filepath.Join(os.Getenv("TEST_CARDS"), "capybara-"+name+".img"), path)
}

// copyImage leaves out zeros.
func copyImage(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(to)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const part = 1 << 20
	zeros := make([]byte, part)
	for at := 0; at < len(data); at += part {
		if b := data[at:min(at+part, len(data))]; !bytes.Equal(b, zeros[:len(b)]) {
			if _, err := f.WriteAt(b, int64(at)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := f.Truncate(int64(len(data))); err != nil {
		t.Fatal(err)
	}
}

// bootCard starts a board from a fresh card of 4 GiB, the way it comes out
// of Raspberry Pi Imager: nothing has formatted the rest of it.
func bootCard(t *testing.T, name string, opts ...string) (*machine, string) {
	t.Helper()
	board := os.Getenv("TEST_BOARD")
	if board == "" {
		t.Skip("run task test:pi4 or test:pi5")
	}
	path := filepath.Join(t.TempDir(), "card.img")
	card(t, name, path)
	if err := os.Truncate(path, 4<<30); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "capybara-base/", "capybara-"+name+"/", 1))
	m := boot(t, append([]string{"-drive", "if=sd,format=raw,file=" + path}, opts...)...)
	banner := m.until(prompt)
	checkKernel(t, banner)
	for _, want := range []string{"Raspberry Pi " + board[2:] + "  /", "SD card  /  WFS2 mounted, first start, volumes 3830 MiB, free 3829", "Ethernet  /  10.0.2.15"} {
		if !strings.Contains(banner, want) {
			t.Fatalf("no %q in %s", want, banner)
		}
	}
	return m, banner
}

func TestBoardBase(t *testing.T) {
	m, _ := bootCard(t, "base")
	m.send("help")
	if got := m.until(prompt); strings.Contains(got, "roomette") || strings.Contains(got, "debian") {
		t.Fatal(got)
	}
	m.expect("roomette", "This image has no guest of that name. See help.\n")
	m.expect("write note kept", "")
	m.expect("volume create disk 1000", "")
	m.send("reboot")
	if got := m.until(prompt); strings.Contains(got, "first start") || !strings.Contains(got, "volumes 3830 MiB") {
		t.Fatal(got)
	}
	m.expect("cat note", "kept\n")
	m.send("volume")
	if got := m.until(prompt); !strings.Contains(got, "disk   disk") {
		t.Fatal(got)
	}
	m.stop()
}

// QEMU's cards stay at 3.3 V, and only its Pi 5 has DMA for them. The rest of
// the driver needs a real board.
func TestBoardDisk(t *testing.T) {
	m, _ := bootCard(t, "base")
	mode := map[string]string{
		"pi4": "        High Speed, 50 MHz, no DMA (the host has none)\n",
		"pi5": "        High Speed, 50 MHz, DMA, not faster: the card offers no 1.8 V\n",
	}[os.Getenv("TEST_BOARD")]
	speed := regexp.MustCompile(`write 8 MiB, \d+ MB/s\nread  8 MiB, \d+ MB/s\n`)
	for range 2 {
		m.send("disk")
		if got := m.until(prompt); !strings.Contains(got, mode) {
			t.Fatalf("no %q in %s", mode, got)
		}
		m.send("disk test 8")
		if got := m.until(prompt); !speed.MatchString(got) || strings.Contains(strings.ToLower(got), "error") {
			t.Fatal(got)
		}
		m.expect("volume", "free   3829 of 3830 MiB\n")
	}
	m.expect("volume create disk.test 1", "")
	m.expect("disk test 8", "the test needs the name disk.test, see volume rm\n")
	m.expect("disk test 1025", "usage: disk test [MIB], up to 1024\n")
	m.stop()
}

// The card boots into the shell, which knows the guest that it came with.
func TestBoardGuests(t *testing.T) {
	for _, tc := range []struct{ name, other, prompt string }{
		{"roomette", "debian", "linux# "}, {"debian", "roomette", "debian# "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := bootCard(t, tc.name)
			m.send("help")
			if got := m.until(prompt); !strings.Contains(got, "\n  "+tc.name+" ") || strings.Contains(got, tc.other) {
				t.Fatal(got)
			}
			m.expect(tc.other, "This image has no guest of that name. See help.\n")
			m.expect("volume create data 2000", "")
			m.expect("write big.vm guest="+tc.name+" cpus=4 memory=512", "")
			free := m.free()
			m.send("start big")
			m.until(prompt)
			m.send(tc.name)
			m.until(tc.prompt)
			check := func(cmd, want string) { t.Helper(); m.ask(tc.prompt, cmd, want) }
			check("uname -srm", "aarch64")
			checkGuestNetwork(t, tc.name, func(cmd, want string) {
				t.Helper()
				m.send(cmd)
				if got := m.until(tc.prompt); !strings.Contains(got, want) {
					t.Fatalf("%s: %q", cmd, got)
				}
			})
			// More than the serial line of a real board carries in a second.
			// The end must arrive, and nothing may be missing.
			m.send("i=0; while [ $i -lt 5000 ]; do echo line$i of many; i=$((i+1)); done")
			out := m.until("line4999 of many\n" + tc.prompt)
			for i := range 5000 {
				if !strings.Contains(out, fmt.Sprintf("line%d of many\n", i)) {
					t.Fatalf("line %d is missing", i)
				}
			}
			m.detach()
			m.attach(1, tc.prompt)
			check("nproc", "\n4\n")
			m.detach()
			m.send("ps")
			if got := m.until(prompt); !regexp.MustCompile(`(?m)^1 +big .* [0-3],[0-3],[0-3],[0-3]$`).MatchString(got) {
				t.Fatal(got)
			}
			m.expect("kill 1", "")
			m.expect("kill 2", "")
			if got := m.free(); got != free {
				t.Errorf("%d KiB are free, %d before", got, free)
			}
			m.stop()
		})
	}
}

type qemuCommand func(name string, args map[string]any)

func pressKeys(command qemuCommand, keys ...string) {
	for _, key := range keys {
		command("send-key", map[string]any{"keys": []map[string]string{{"type": "qcode", "data": key}}, "hold-time": 30})
		time.Sleep(60 * time.Millisecond)
	}
}

// brightPixels tells how much text is on the screen.
func brightPixels(t *testing.T, command qemuCommand) int {
	t.Helper()
	time.Sleep(300 * time.Millisecond)
	file := filepath.Join(t.TempDir(), "screen.ppm")
	command("screendump", map[string]any{"filename": file})
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if save := os.Getenv("TEST_SCREEN"); save != "" {
		os.WriteFile(save, data, 0o644)
	}
	var width, height int
	if _, err := fmt.Sscanf(string(data), "P6\n%d %d", &width, &height); err != nil || width < 640 {
		t.Fatal(width, height, err)
	}
	n := 0
	for p := data[len(data)-3*width*height:]; len(p) >= 3; p = p[3:] {
		if p[0] > 128 && p[1] > 128 && p[2] > 128 {
			n++
		}
	}
	return n
}

// A USB keyboard and the display, without the serial line.
func TestBoardKeyboard(t *testing.T) {
	path := controlSocket(t)
	bus, opts := "usb-bus.0", []string{"-qmp", "unix:" + path + ",server=on,wait=off"}
	if os.Getenv("TEST_BOARD") == "pi4" {
		bus, opts = "xhci.0", append(opts, "-device", "qemu-xhci,id=xhci,bus=pcie.1")
	}
	m, banner := bootCard(t, "base", append(opts, "-device", "usb-hub,bus="+bus, "-device", "usb-kbd,id=keys,port=1.1,bus="+bus)...)
	if !strings.Contains(banner, "2 USB devices, keyboard (US layout)") {
		t.Fatal(banner)
	}
	command := control(t, path)
	before := brightPixels(t, command)
	pressKeys(command, "h", "e", "l", "p", "ret")
	if got := m.until(prompt); !strings.HasPrefix(got, "help\n  ls") {
		t.Fatal(got)
	}
	if after := brightPixels(t, command); before < 500 || after < 2*before {
		t.Fatalf("%d bright pixels before help, %d after", before, after)
	}
	command("device_del", map[string]any{"id": "keys"})
	if got := m.until(prompt); !strings.Contains(got, "USB keyboard disconnected") {
		t.Fatal(got)
	}
	command("device_add", map[string]any{"driver": "usb-kbd", "id": "keys2", "bus": bus, "port": "1.1"})
	if got := m.until(prompt); !strings.Contains(got, "USB keyboard connected") {
		t.Fatal(got)
	}
	pressKeys(command, "l", "s", "ret")
	if got := m.until(prompt); got != "ls\n2  keyboard\n"+prompt {
		t.Fatal(got)
	}
	m.expect("write note serial too", "")
	chooseByKeys(m, command)
	m.stop()
}
