//go:build integration

package test

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The kernel interfaces under a desktop, without one: shared memory that
// passes through sockets, and pseudo-terminals.
func TestDesktopABI(t *testing.T) {
	elf := os.Getenv("TEST_DESKTOP")
	if elf == "" {
		t.Skip("run make test-desktop-abi")
	}
	path := filepath.Join(t.TempDir(), "apps.img")
	image(t, "create", path, "256")
	image(t, "import-image", path, "program", elf)
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(prompt))
	free := m.free()
	for _, cpus := range []string{"1", "4"} {
		m.expect("write abi.vm image=program guest=native memory=128 cpus="+cpus, "")
		m.send("start abi")
		m.until(prompt)
		got := m.until(prompt)
		if !strings.Contains(got, "abi exited with status 0") {
			m.send("log abi")
			t.Fatalf("%s CPUs: %s\n%s", cpus, got, m.until(prompt))
		}
		m.send("log abi")
		if log := m.until(prompt); !strings.Contains(log, "desktop ABI OK") {
			t.Fatal(log)
		}
	}
	if now := m.free(); now != free {
		t.Fatalf("shared memory or a terminal leaked, %d -> %d KiB", free, now)
	}
	// The end of a desktop, whose threads wait for the terminal in a window.
	for _, cpus := range []string{"1", "4"} {
		name := "stay" + cpus
		m.expect("write "+name+".vm image=program guest=native memory=128 arg=stay cpus="+cpus, "")
		m.expect("kill "+m.start(name, "window open"), "")
		m.gone(name)
		if now := m.free(); now != free {
			t.Fatalf("a killed desktop left something behind, %d -> %d KiB", free, now)
		}
	}
}

// start runs a guest until its log has a text, and returns its number.
func (m *machine) start(name, text string) string {
	m.t.Helper()
	m.send("start " + name)
	_, id, ok := strings.Cut(m.until(prompt), "Started process ")
	if !ok {
		m.t.Fatal("not started")
	}
	id, _, _ = strings.Cut(id, ".")
	m.logs(name, text)
	return id
}

// answer skips the news of a guest that has ended meanwhile, which come with a
// prompt of their own.
func (m *machine) answer(command string) string {
	m.t.Helper()
	m.send(command)
	for {
		if got := m.until(prompt); strings.Contains(got, command+"\n") {
			return got
		}
	}
}

// logs waits for a text in the log of a guest.
func (m *machine) logs(name, text string) string {
	m.t.Helper()
	for begin := time.Now(); ; {
		got := m.answer("log " + name)
		if strings.Contains(got, text) {
			return got
		}
		if strings.Contains(got, "panic") || time.Since(begin) > 30*time.Second {
			m.t.Fatal(got)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (m *machine) gone(name string) {
	m.t.Helper()
	for {
		if !strings.Contains(m.answer("ps"), name) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// monitor is the other end of the machine's screen, keyboard and tablet.
type monitor struct {
	t *testing.T
	*json.Encoder
	*json.Decoder
}

func dialMonitor(t *testing.T, socket string) *monitor {
	t.Helper()
	c, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	q := &monitor{t, json.NewEncoder(c), json.NewDecoder(c)}
	var hello any
	if err := q.Decode(&hello); err != nil {
		t.Fatal(err)
	}
	q.do("qmp_capabilities", map[string]any{})
	return q
}

func (q *monitor) do(command string, arguments any) {
	q.t.Helper()
	if err := q.Encode(map[string]any{"execute": command, "arguments": arguments}); err != nil {
		q.t.Fatal(err)
	}
	for {
		var answer struct{ Return, Error json.RawMessage }
		if err := q.Decode(&answer); err != nil || answer.Error != nil {
			q.t.Fatal(command, err, string(answer.Error))
		}
		if answer.Return != nil {
			return
		}
	}
}

func (q *monitor) event(kind string, data map[string]any) {
	q.t.Helper()
	q.do("input-send-event", map[string]any{"events": []any{map[string]any{"type": kind, "data": data}}})
}

func (q *monitor) key(code string, down bool) {
	q.t.Helper()
	q.event("key", map[string]any{"down": down, "key": map[string]any{"type": "qcode", "data": code}})
	time.Sleep(5 * time.Millisecond) // QEMU drops keys when 32 of them wait
}

// picture returns the screen, as rows of three bytes for each dot.
func (q *monitor) picture() (width int, dots []byte) {
	q.t.Helper()
	path := filepath.Join(q.t.TempDir(), "screen.ppm")
	q.do("screendump", map[string]any{"filename": path})
	data, err := os.ReadFile(path)
	if err != nil {
		q.t.Fatal(err)
	}
	var height int
	if _, err := fmt.Sscanf(string(data[:min(len(data), 40)]), "P6\n%d %d\n255\n", &width, &height); err != nil {
		q.t.Fatal(err)
	}
	return width, data[len(data)-3*width*height:]
}

// shows waits for colors at places of the screen.
func (q *monitor) shows(want map[[2]int]string) {
	q.t.Helper()
	for begin := time.Now(); ; {
		width, dots := q.picture()
		wrong := ""
		for at, color := range want {
			i := 3 * (at[1]*width + at[0])
			if got := fmt.Sprintf("%x", dots[i:i+3]); got != color {
				wrong = fmt.Sprintf("%v is %s instead of %s", at, got, color)
			}
		}
		if wrong == "" {
			return
		}
		if time.Since(begin) > 30*time.Second {
			if keep := os.Getenv("TEST_SCREEN"); keep != "" {
				q.do("screendump", map[string]any{"filename": keep})
			}
			q.t.Fatal(wrong)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A program draws on the screen of the machine and gets its keyboard. The
// console has both before and after.
func TestDesktopDisplay(t *testing.T) {
	elf := os.Getenv("TEST_DESKTOP")
	if elf == "" {
		t.Skip("run make test-desktop-abi")
	}
	dir := t.TempDir()
	path, socket := filepath.Join(dir, "apps.img"), filepath.Join(dir, "qmp")
	image(t, "create", path, "256")
	image(t, "import-image", path, "program", elf)
	m := boot(t, append(diskArgs(path), "-device", "virtio-gpu-device,xres=800,yres=600", "-device", "virtio-keyboard-device",
		"-device", "virtio-tablet-device", "-qmp", "unix:"+socket+",server=on,wait=off")...)
	checkKernel(t, m.until(prompt))
	q := dialMonitor(t, socket)
	free := m.free()
	const paper = "101923"
	q.shows(map[[2]int]string{{0, 0}: paper, {799, 599}: paper})

	// Without the permission there is no screen.
	m.expect("write none.vm image=program guest=native memory=128 arg=display", "")
	m.start("none", "no such file or directory")
	m.gone("none")

	for _, cpus := range []string{"1", "4"} {
		name := "display" + cpus
		m.expect("write "+name+".vm image=program guest=native display=on memory=128 arg=display cpus="+cpus, "")
		m.start(name, "four colors")
		q.shows(map[[2]int]string{{0, 0}: "ff0000", {799, 0}: "00ff00", {0, 599}: "0000ff", {799, 599}: "ffffff", {399, 299}: "ff0000", {400, 300}: "ffffff"})
		q.key("a", true)
		q.key("a", false)
		q.do("input-send-event", map[string]any{"events": []any{
			map[string]any{"type": "abs", "data": map[string]any{"axis": "x", "value": 1000}},
			map[string]any{"type": "abs", "data": map[string]any{"axis": "y", "value": 32767}}}})
		q.event("btn", map[string]any{"down": true, "button": "left"})
		m.logs(name, "pressed at 1000 32767")
		q.event("btn", map[string]any{"down": false, "button": "left"})
		m.logs(name, "one square")
		q.shows(map[[2]int]string{{99, 100}: "ff0000", {100, 100}: "ffffff", {149, 149}: "ffffff", {150, 150}: "ff0000", {120, 420}: "0000ff"})

		// The console can have the screen meanwhile, and what is typed there.
		hidden := func(key string) {
			for _, k := range []string{"ctrl", "alt", key} {
				q.key(k, true)
			}
			for _, k := range []string{key, "alt", "ctrl"} {
				q.key(k, false)
			}
		}
		hidden("f1")
		q.shows(map[[2]int]string{{0, 0}: paper, {799, 599}: paper})
		for _, k := range []string{"b", "ret"} {
			q.key(k, true)
			q.key(k, false)
		}
		if got := m.until("try help"); !strings.Contains(got, "b") {
			t.Fatal(got)
		}
		m.until(prompt)
		hidden("f2")
		q.shows(map[[2]int]string{{0, 0}: "ff0000", {100, 100}: "ffffff", {799, 599}: "ffffff"})
		q.key("b", true)
		t.Log(m.logs(name, "all blue"))
		q.shows(map[[2]int]string{{0, 0}: "0000ff", {799, 599}: "0000ff", {120, 120}: "0000ff"})
		q.key("b", false)
		q.key("c", true)
		m.logs(name, "display OK")
		q.key("c", false)
		m.gone(name)
		q.shows(map[[2]int]string{{0, 0}: paper, {799, 599}: paper})
		if now := m.free(); now != free {
			t.Fatalf("a display leaked, %d -> %d KiB", free, now)
		}
	}
}

// The GPU of a virtual machine draws what the CPU would. QEMU needs a display
// with OpenGL for it.
func TestDesktopGPU(t *testing.T) {
	elf := os.Getenv("TEST_DESKTOP_GPU")
	if elf == "" {
		t.Skip("run make test-desktop-gpu")
	}
	path := filepath.Join(t.TempDir(), "apps.img")
	image(t, "create", path, "256")
	image(t, "import-image", path, "program", elf)
	m := boot(t, append(diskArgs(path), "-display", os.Getenv("TEST_DISPLAY"), "-device", "virtio-gpu-gl-device,xres=800,yres=600")...)
	checkKernel(t, m.until(prompt))
	free := m.free()
	for _, cpus := range []string{"1", "4"} {
		name := "gpu" + cpus
		m.expect("write "+name+".vm image=program guest=native display=on memory=256 arg=-test.v arg=-test.run=GPU cpus="+cpus, "")
		m.start(name, "RUN   TestGPU")
		m.gone(name)
		m.send("log " + name)
		log := m.until(prompt)
		if !strings.Contains(log, "--- PASS: TestGPU") {
			t.Fatal(log)
		}
		if now := m.free(); now != free {
			t.Fatalf("the GPU leaked memory, %d -> %d KiB", free, now)
		}
	}
}

// write types a text on a US keyboard.
func (q *monitor) write(text string) {
	q.t.Helper()
	names := map[rune]string{' ': "spc", '.': "dot", '/': "slash", '\n': "ret", ':': "semicolon", '>': "dot"}
	for _, c := range text {
		name, shift := names[c], c == ':' || c == '>'
		if name == "" {
			name = string(c)
		}
		if shift {
			q.key("shift", true)
		}
		q.key(name, true)
		q.key(name, false)
		if shift {
			q.key("shift", false)
		}
	}
}

func (q *monitor) chord(keys ...string) {
	q.t.Helper()
	for _, k := range keys {
		q.key(k, true)
	}
	for i := range keys {
		q.key(keys[len(keys)-1-i], false)
	}
}

// Somebody opens a terminal and a browser from the launcher and uses them.
func TestDesktop(t *testing.T) {
	files := os.Getenv("TEST_DESKTOP_FILES")
	if files == "" {
		t.Skip("run make test-desktop")
	}
	dir := t.TempDir()
	path, socket := filepath.Join(dir, "desktop.img"), filepath.Join(dir, "qmp")
	image(t, "create", path, "1024")
	image(t, "import-image", path, "desktop", filepath.Join(files, "compositor"))
	image(t, "import", path, "desktop-files", filepath.Join(files, "files.img"))
	image(t, "put", path, "../desktop/files/desktop.vm", "desktop.vm")
	visits := make(chan string, 10)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/favicon.ico" {
			visits <- r.URL.Path
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<!doctype html><title>Page</title><body style="background:#123456;color:white">Hello</body>`)
	}))
	defer web.Close()

	last := time.Now()
	step := func(name string) {
		t.Logf("%-9s %5d ms", name, time.Since(last).Milliseconds())
		last = time.Now()
	}
	m := boot(t, append(diskArgs(path), "-device", "virtio-gpu-device,xres=800,yres=600", "-device", "virtio-keyboard-device",
		"-device", "virtio-tablet-device", "-qmp", "unix:"+socket+",server=on,wait=off")...)
	checkKernel(t, m.until(prompt)) // the desktop starts after the first questions
	q := dialMonitor(t, socket)
	step("boot")
	m.logs("desktop", "WAYLAND_DISPLAY")
	const paper, terminal = "17191d", "23262b"
	corner, center := [2]int{4, 595}, [2]int{400, 400}
	q.shows(map[[2]int]string{corner: paper, center: paper})
	step("desktop")

	q.chord("meta_l")
	q.write("term\n")
	q.shows(map[[2]int]string{corner: paper, center: terminal})
	step("terminal")
	q.chord("meta_l", "up")
	q.shows(map[[2]int]string{corner: terminal, center: terminal})
	q.write("echo terminal works > /dev/console\n")
	m.logs("desktop", "terminal works")
	step("command")
	q.chord("meta_l", "q")
	q.shows(map[[2]int]string{corner: paper, center: paper})

	q.chord("meta_l")
	q.write("scout\n")
	q.shows(map[[2]int]string{{400, 540}: "1a1c20"})
	step("browser")
	q.chord("meta_l", "up")
	q.write("10.0.2.2:" + web.URL[strings.LastIndexByte(web.URL, ':')+1:] + "/hello\n")
	select {
	case got := <-visits:
		if got != "/hello" {
			t.Fatal("visited", got)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("the browser did not visit the page")
	}
	step("request")
	q.shows(map[[2]int]string{corner: "123456", center: "123456"})
	step("page")

	// Its processes go with it, and the console is back.
	m.expect("kill desktop", "")
	m.gone("desktop")
	q.shows(map[[2]int]string{{0, 0}: "101923", {799, 599}: "101923"})
	step("end")
}
