//go:build integration

package test

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/test/firmware"
)

// Read the kernel off the actual SD image. QEMU supplies the hardware
// model but has no Pi boot firmware. Exercise a card larger than the image.
func doomBoard(t *testing.T, disk, board string) []string {
	t.Helper()
	if err := os.Truncate(disk, 4<<30); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(disk)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	start, err := firmware.Choose(f, board, false)
	if err != nil {
		t.Fatal(err)
	}
	if start.Config["kernel_address"] != "0x80000" || start.Config["arm_64bit"] != "1" {
		t.Fatal(start.Config)
	}
	kernel := filepath.Join(t.TempDir(), "kernel8.img")
	if err := os.WriteFile(kernel, start.Kernel, 0600); err != nil {
		t.Fatal(err)
	}
	ports, opts := usbPorts()
	return append(opts, "-kernel", kernel, "-device", "usb-kbd,"+ports[0], "-device", "usb-mouse,"+ports[1])
}

// TestDoomLocal needs no browser, network input or access to the game's
// internals. Send real device events and inspect the display QEMU shows.
func TestDoomLocal(t *testing.T) {
	disk := os.Getenv("TEST_DOOM")
	if disk == "" {
		t.Skip("run make test-doom or make test-doom-pi4/5")
	}
	socket := controlSocket(t)
	opts := append(diskArgs(disk), "-qmp", "unix:"+socket+",server=on,wait=off")
	board := os.Getenv("TEST_BOARD")
	var sound string
	if board != "" {
		opts = append(opts, doomBoard(t, disk, board)...)
	} else if os.Getenv("TEST_DOOM_SOUND") != "" {
		sound = filepath.Join(t.TempDir(), "effects.wav")
		opts = append(opts, "-audiodev", "wav,id=effects,out.frequency=11025,path="+sound,
			"-device", "virtio-sound-device,streams=1,audiodev=effects")
	}
	m := boot(t, opts...)
	// Do not let the serial test harness answer any setup questions.
	// A physical Pi may have only a monitor and a USB keyboard.
	m.asks = true
	m.until("doom: Started process ")
	setup := os.Getenv("NETWORK") == "on"
	if board != "" {
		m.until(which)
	} else if setup {
		m.until(question)
	} else {
		m.until(prompt)
	}
	cmd := control(t, socket)
	path := filepath.Join(t.TempDir(), "game.ppm")
	capture := func() []byte {
		t.Helper()
		cmd("screendump", map[string]any{"filename": path})
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		picture, ok := bytes.CutPrefix(b, []byte("P6\n640 480\n255\n"))
		if !ok || len(picture) != 640*480*3 {
			t.Fatalf("unexpected screen: %q", b[:min(len(b), 20)])
		}
		return picture
	}
	// Poll for a visual change, allowing for slow software emulation.
	wait := func(action string, ready func([]byte) bool) []byte {
		t.Helper()
		deadline := time.Now().Add(12 * time.Second)
		if action == "demo" {
			// DOOM II shows the title for eleven seconds of game time.
			deadline = time.Now().Add(35 * time.Second)
		}
		for {
			time.Sleep(100 * time.Millisecond)
			picture := capture()
			if save := os.Getenv("TEST_SCREEN"); save != "" {
				if err := os.WriteFile(save+"-"+strings.ReplaceAll(action, " ", "-")+".ppm", append([]byte("P6\n640 480\n255\n"), picture...), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if ready(picture) {
				return picture
			}
			if time.Now().After(deadline) {
				t.Fatalf("no screen change for %s", action)
			}
		}
	}
	wait("title", func(p []byte) bool { return redPixels(p, 0, 0, 640, 480) > 10000 })
	// Both the DOOM II title and the health field contain red pixels.
	// Require the status bar to have settled across its entire width,
	// including the zero percent armor indicator on the right.
	var bottom []byte
	statusBar := func(p []byte) bool {
		bar := p[640*3*454:]
		stable := bytes.Equal(bottom, bar)
		bottom = bar
		return stable && redPixels(p, 98, 411, 200, 451) > 1100 &&
			redPixels(p, 414, 411, 466, 451) > 500 && redPixels(p, 356, 411, 407, 451) < 50
	}
	if os.Getenv("TEST_DOOM_DEMO") == "1" {
		wait("demo", statusBar)
		bottom = nil
	}
	pressKeys(cmd, "ret", "ret")
	switch strings.ToLower(os.Getenv("TEST_IWAD")) {
	case "doom1", "doom", "doomu":
		pressKeys(cmd, "ret")
	}
	pressKeys(cmd, "ret")
	wait("status bar", statusBar)
	pressKeys(cmd, "grave_accent", "i", "d", "k", "f", "a")
	wait("cheat prompt", func(p []byte) bool { return redPixels(p, 8, 8, 184, 37) > 800 && redPixels(p, 12, 40, 426, 60) > 600 })
	pressKeys(cmd, "ret")
	armed := wait("200% armor", func(p []byte) bool { return redPixels(p, 356, 411, 407, 451) > 300 })
	cmd("input-send-event", map[string]any{"events": []any{map[string]any{"type": "rel", "data": map[string]any{"axis": "x", "value": 120}}}})
	turned := wait("mouse turn", func(p []byte) bool {
		different := 0
		for i := 640 * 3 * 72; i < 640*3*310; i += 3 {
			if p[i] != armed[i] {
				different++
			}
		}
		return different > 25000
	})
	// The pistol may still be rising after the transition. Hold the
	// button until the first shot, even on a slow emulated CPU.
	fire := func(down bool) {
		cmd("input-send-event", map[string]any{"events": []any{map[string]any{
			"type": "btn", "data": map[string]any{"button": "left", "down": down},
		}}})
	}
	fire(true)
	wait("ammo spent", func(p []byte) bool {
		return redPixels(p, 4, 411, 89, 451) != redPixels(turned, 4, 411, 89, 451)
	})
	fire(false)
	pressKeys(cmd, "f2", "ret", "c", "a", "p", "y", "ret")
	time.Sleep(400 * time.Millisecond)
	pressKeys(cmd, "f10", "y")
	wait("console restored", func(p []byte) bool { return redPixels(p, 0, 0, 640, 480) == 0 })
	if board != "" {
		pressKeys(cmd, "ret") // choose US
		m.until(question)
	}
	if setup {
		pressKeys(cmd, "ret") // defer the password
	} else {
		m.until("doom exited with status 0\n")
	}
	m.until(prompt)
	pressKeys(cmd, "l", "s", "ret")
	if got := m.until(prompt); !strings.Contains(got, "doom.vm") {
		t.Fatal(got)
	}
	pressKeys(cmd, "p", "o", "w", "e", "r", "o", "f", "f", "ret")
	m.until("Powering off.\n")
	if err := m.cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if sound != "" {
		audio, err := os.ReadFile(sound)
		if err != nil {
			t.Fatal(err)
		}
		// QEMU can leave both length fields zero when the guest powers off.
		if len(audio) <= 44 || string(audio[:4]) != "RIFF" || string(audio[36:40]) != "data" ||
			binary.LittleEndian.Uint16(audio[22:]) != 2 || binary.LittleEndian.Uint32(audio[24:]) != 11025 ||
			binary.LittleEndian.Uint16(audio[34:]) != 16 || len(audio[44:])-bytes.Count(audio[44:], []byte{0}) < 1024 {
			t.Fatal("missing stereo PCM output from VirtIO sound")
		}
	}
	files := filepath.Join(t.TempDir(), "game.img")
	image(t, "export", disk, "game", files)
	if data := image(t, "cat", files, "doomsav0.dsg"); !strings.HasPrefix(data, "CAPY\x00") {
		t.Fatal("missing saved game")
	}
}

func redPixels(rgb []byte, left, top, right, bottom int) int {
	count := 0
	for y := top; y < bottom; y++ {
		for x := left; x < right; x++ {
			i := (640*y + x) * 3
			if rgb[i] > 70 && rgb[i+1] < 30 && rgb[i+2] < 30 {
				count++
			}
		}
	}
	return count
}
