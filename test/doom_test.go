//go:build integration

package test

import (
	"bytes"
	"encoding/binary"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDoom drives the same display as the browser, using a disposable
// install of the player's IWAD. It never opens the interactive disk.
func TestDoom(t *testing.T) {
	disk := os.Getenv("TEST_DOOM")
	if disk == "" {
		t.Skip("run make test-doom-web with DOOM_SRC and IWAD")
	}
	url := nativeForward(t)
	m := withDisk(t, disk)
	m.send("attach doom")
	log := m.until("DOOM ready on port 8182\n")
	m.detach()

	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	request := func(path string, data []byte, status int) []byte {
		t.Helper()
		var resp *http.Response
		var err error
		if data == nil {
			resp, err = client.Get(url + path)
		} else {
			resp, err = client.Post(url+path, "application/octet-stream", bytes.NewReader(data))
		}
		if err != nil {
			m.send("log doom")
			t.Fatalf("%s: %v\n%s", path, err, m.until(prompt))
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status || len(body) == 0 {
			t.Fatalf("%s: HTTP %d, %d bytes, %v", path, resp.StatusCode, len(body), err)
		}
		return body
	}
	if !bytes.Contains(request("", nil, 200), []byte("<canvas")) {
		t.Fatal("missing display")
	}
	request("display.js", nil, 200)
	request("style.css", nil, 200)
	request("frame", make([]byte, 19), 400)
	request("frame", make([]byte, 21), 400)

	const palette, pixels, audio = 256 * 3, 320 * 200, 11025 / 35 * 2 * 2
	silent := make([]byte, audio)
	sound := false
	send := func(controls [20]byte) []byte {
		t.Helper()
		b := request("frame", controls[:], 200)
		if len(b) != palette+pixels+audio {
			t.Fatalf("frame has %d bytes", len(b))
		}
		sound = sound || !bytes.Equal(b[palette+pixels:], silent)
		return b[palette : palette+pixels]
	}
	frame := func(key byte, turn int16) []byte {
		t.Helper()
		var controls [20]byte
		binary.LittleEndian.PutUint16(controls[:], uint16(turn))
		controls[3] = key
		return send(controls)
	}
	tap := func(key byte) []byte {
		t.Helper()
		frame(key, 0)
		return frame(0, 0)
	}
	const enter, tab, fire, save, load = 13, 9, 157, 188, 189
	title := frame(0, 0)
	if bytes.Equal(title, tap(enter)) {
		t.Fatal("Enter did not open the menu")
	}
	tap(enter) // New Game
	if !strings.Contains(log, "DOOM 2:") {
		tap(enter) // first episode
	}
	tap(enter) // difficulty
	for range 65 {
		frame(0, 0) // melt transition and weapon raise
	}

	view := frame(0, 0)
	if bytes.Equal(view, title) || bytes.Equal(view, frame(0, 80)) {
		t.Fatal("mouse turn did not change the level view")
	}
	if screen := tap(tab); bytes.Count(screen, []byte{0}) < pixels/2 {
		t.Fatal("Tab did not open the automap")
	}
	tap(tab)

	sound = false
	for range 12 {
		frame(fire, 0)
	}
	if !sound {
		t.Fatal("no sound when firing")
	}

	// The D, F and A movement/fire aliases must not insert extra keys
	// into a typed cheat. Check the armor digits on the status bar.
	for _, key := range []byte("idfa") {
		tap(key)
	}
	armed := frame(0, 0)
	if !doomChanged(view, armed, 178, 171, 43, 16) {
		t.Fatal("typing idfa did not grant armor")
	}
	// The cheat prompt sends a whole sequence as ordered taps.
	// IDKFA adds all three key icons.
	var code [20]byte
	code[19] = 1
	copy(code[3:], "idkfa")
	send(code)
	unlocked := frame(0, 0)
	for _, y := range []int{171, 181, 191} {
		if !doomChanged(armed, unlocked, 239, y, 8, 5) {
			t.Fatalf("idkfa did not add the key at y=%d", y)
		}
	}

	tap(save)
	tap(enter)
	for _, key := range []byte("capy") {
		tap(key)
	}
	tap(enter)
	for range 4 {
		frame(0, 0)
	}
	m.stop()
	files := filepath.Join(t.TempDir(), "files.img")
	image(t, "export", disk, "game", files)
	if data := image(t, "cat", files, "doomsav0.dsg"); !strings.HasPrefix(data, "CAPY\x00") {
		t.Fatal("missing save description")
	}

	// Reopen the saved game in a new process, with fresh memory addresses.
	client.CloseIdleConnections()
	m = withDisk(t, disk)
	m.send("attach doom")
	m.until("DOOM ready on port 8182\n")
	m.detach()
	frame(0, 0)
	tap(load)
	tap(enter)
	for range 65 {
		frame(0, 0)
	}
	restored := frame(0, 0)
	if doomChanged(unlocked, restored, 239, 171, 8, 25) {
		t.Fatal("saved keys did not survive a reboot and load")
	}
	m.stop()
}

// doomChanged reports whether a rectangle of the 320-pixel-wide display changed.
func doomChanged(before, after []byte, x, y, width, height int) bool {
	for row := y; row < y+height; row++ {
		i := row*320 + x
		if !bytes.Equal(before[i:i+width], after[i:i+width]) {
			return true
		}
	}
	return false
}
