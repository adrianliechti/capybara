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

// Management tests that launch Timmy need the default card and its
// matching kernel, including on the second boot from the same image.
func defaultDisk(t *testing.T, path string) {
	t.Helper()
	if os.Getenv("TEST_BOARD") == "" {
		image(t, "create", path, "1024")
		return
	}
	card(t, "default", path)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "capybara-base/", "capybara-default/", 1))
	diskTool(t, "grow", path, "4096")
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
	const storage = "SD card  /  WFS2 mounted, first start, volumes 3830 MiB, free 3829"
	if m.bootedZsh {
		if strings.Contains(banner, "WFS2 mounted") {
			t.Fatal(banner)
		}
		m.send("logs")
		m.early = m.until(prompt)
		if !strings.Contains(m.early, storage) {
			t.Fatal(m.early)
		}
	} else if !strings.Contains(banner, storage) {
		t.Fatal(banner)
	}
	for _, want := range []string{"Raspberry Pi " + board[2:] + "  /", "Ethernet  /  10.0.2.15"} {
		if !strings.Contains(banner, want) {
			t.Fatalf("no %q in %s", want, banner)
		}
	}
	return m, banner
}

func TestBoardBase(t *testing.T) {
	m, _ := bootCard(t, "base")
	wifi := os.Getenv("TEST_PI_WIFI") == "on"
	m.send("help")
	if got := m.until(prompt); strings.Contains(got, "mola") || strings.Contains(got, "timmy") || strings.Contains(got, "wifi join") != wifi {
		t.Fatal(got)
	}
	if wifi {
		m.expect("wifi", "There is no Wi-Fi adapter. It has to be an Edimax EW-7811Un or another with the\nchip RTL8188CU.\n")
		m.expect("wifi forget extra", "usage: wifi [scan | join [NAME] | forget]\n")
		m.expect("wifi look", "Use wifi join.\n")
		m.expect("write wifi kept", "")
		m.expect("wifi forget", "")
		m.expect("cat wifi", "kept\n")
	} else {
		m.expect("wifi", "Wi-Fi needs a Raspberry Pi image built with PI_WIFI=on.\n")
	}
	m.expect("mola", "This image has no guest of that name. See help.\n")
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

// The 1 GiB model maps the kernel and bundled programs into low RAM at EL2.
func TestBoardSmall(t *testing.T) {
	if os.Getenv("TEST_BOARD") != "pi5" {
		t.Skip("only the emulated Pi 5 can change memory size")
	}
	m, banner := bootCard(t, "default", "-m", "1G")
	if !strings.Contains(banner, "Raspberry Pi 5  /  1 GiB") {
		t.Fatal(banner)
	}
	if free := m.free(); free < 256<<10 || free >= 1<<20 {
		t.Fatalf("unexpected free memory: %d KiB", free)
	}
	m.expect("write note kept", "")
	// Boot a bundled guest to check that relocation kept its image intact.
	m.expect("write small.vm guest=mola memory=128 console=on", "")
	m.send("reboot")
	m.until(linux)
	m.ask(linux, "uname -m", "aarch64")
	m.key(stopKey)
	m.until(prompt)
	m.expect("cat note", "kept\n")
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

// The default card boots into the shell too, which knows the guests on it.
func TestBoardGuests(t *testing.T) {
	m, _ := bootCard(t, "default")
	m.send("help")
	got := m.until(prompt)
	for _, name := range []string{"mola", "timmy"} {
		if strings.Contains(got, "\n  "+name+" ") == m.bootedZsh {
			t.Fatal(got)
		}
		if m.bootedZsh {
			m.expect(name, "Run that command in Zsh.\n")
		}
	}
	m.expect("volume create data 2000", "")
	m.expect("write big.vm guest=mola cpus=4 memory=512", "")
	free := m.free()
	m.send("start big")
	m.until(prompt)
	m.guestShell()
	m.send("mola")
	m.until(linux)
	check := func(cmd, want string) { t.Helper(); m.ask(linux, cmd, want) }
	check("uname -srm", "aarch64")
	checkGuestNetwork(t, check)
	// More than the serial line of a real board carries in a second.
	// The end must arrive, and nothing may be missing.
	m.send("i=0; while [ $i -lt 5000 ]; do echo line$i of many; i=$((i+1)); done")
	out := m.until("line4999 of many\n" + linux)
	for i := range 5000 {
		if !strings.Contains(out, fmt.Sprintf("line%d of many\n", i)) {
			t.Fatalf("line %d is missing", i)
		}
	}
	if m.bootedZsh {
		m.key(detachKey)
		m.until(zshPrompt)
		m.leaveGuestShell()
	} else {
		m.detach()
	}
	m.attach(1, linux)
	check("nproc", "\n4\n")
	m.detach()
	m.send("ps")
	if got := m.until(prompt); !regexp.MustCompile(`(?m)^1 +big .* [0-3],[0-3],[0-3],[0-3]$`).MatchString(got) {
		t.Fatal(got)
	}
	m.expect("kill 1", "")
	m.expect("kill mola", "")
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}

	hub := newRegistry(t)
	m.expect("write box.vm run="+hub.at+"box", "")
	m.send("start box")
	m.until(prompt)
	m.send("attach 1")
	m.until(box)
	m.ask(box, "uname -m; cat /etc/motd", "\naarch64\nsecond\n")
	checkContainerNetwork(t, m)
	m.send("exit")
	m.until("Roomette exited with status 0\n" + prompt)
	m.stop()
}

type qemuCommand func(name string, args map[string]any)

func pressKeys(command qemuCommand, keys ...string) {
	for _, key := range keys {
		command("send-key", map[string]any{"keys": []map[string]string{{"type": "qcode", "data": key}}, "hold-time": 30})
		time.Sleep(60 * time.Millisecond)
	}
}

func captureScreen(t *testing.T, command qemuCommand) []byte {
	t.Helper()
	time.Sleep(300 * time.Millisecond)
	file := filepath.Join(t.TempDir(), "screen.ppm")
	command("screendump", map[string]any{"filename": file})
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// brightPixels tells how much text is on the screen.
func brightPixels(t *testing.T, command qemuCommand) int {
	t.Helper()
	data := captureScreen(t, command)
	if save := os.Getenv("TEST_SCREEN"); save != "" {
		if err := os.WriteFile(save, data, 0o644); err != nil {
			t.Fatal(err)
		}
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
	if got := m.until(prompt); got != "ls\ndir  mnt/\n2  keyboard\n"+prompt {
		t.Fatal(got)
	}
	m.expect("write note serial too", "")
	chooseByKeys(m, command)
	m.stop()
}

// On a default card the two launchers are commands. No workload runs or
// needs a configuration file, and a container can keep its data on USB.
func TestBoardTimmy(t *testing.T) {
	if os.Getenv("TEST_BOARD") == "" {
		t.Skip("run make test-pi4 or test-pi5")
	}
	hub := newRegistry(t)
	path := filepath.Join(t.TempDir(), "stick.img")
	usbImage(t, path, "1024")
	m, _ := bootCard(t, "default", usbStick(path)...)
	m.appears(mounted + "1014\n")
	m.ask(prompt, "ls /mnt", "archive/")
	m.expect("write /mnt/archive/note mounted", "")
	m.ask(prompt, "cat /mnt/archive/note", "mounted")
	m.expect("rm /mnt/archive/note", "")
	m.expect("ps", "ID  NAME      CPU ms  MEMORY KiB  CPU  ADDRESS\n")
	at := m.guestShell()
	m.ask(at, "timmy", "timmy run [OPTIONS] IMAGE")
	m.send("timmy run -it -v /mnt/archive/.volumes/data:/db " + hub.at + "box")
	m.until(box)
	m.ask(box, "echo on-usb >/db/marker; sync", "")
	m.send("exit")
	m.guestStatus(0)
	m.send("timmy run --rm -v /mnt/archive/.volumes/data:/again:ro " + hub.at + "box cat /again/marker")
	if got := m.guestStatus(0); !strings.Contains(got, "\non-usb\n") {
		t.Fatal(got)
	}
	if m.bootedZsh {
		m.send("timmy run " + hub.at + "box sh -c 'echo \"two words\"; exit 7'")
		if got := m.guestStatus(7); !strings.Contains(got, "\ntwo words\n") {
			t.Fatal(got)
		}
		m.leaveGuestShell()
	}
	m.send("ls")
	if got := m.until(prompt); strings.Contains(got, ".vm") {
		t.Fatal(got)
	}
	m.stop()
}

// A project on removable storage can keep both its working files and its
// database with it. Boot from a fresh card each time to rule out main.
func TestBoardComposeMount(t *testing.T) {
	if os.Getenv("TEST_BOARD") == "" {
		t.Skip("run make test-pi4 or test-pi5")
	}
	hub := newRegistry(t)
	dir := t.TempDir()
	a, b := filepath.Join(dir, "project.img"), filepath.Join(dir, "other.img")
	usbImage(t, a, "1024")
	usbImage(t, b, "32")
	diskTool(t, "label", b, "other")
	id := strings.TrimSpace(diskTool(t, "uuid", a))
	root := "/mnt/by-uuid/" + id
	putFile(t, a, "compose.yaml", `services:
  writer:
    image: `+hub.at+`box
    mem_limit: 256m
    volumes:
      - state:/data
      - ./shared:/work
    command: ["sh","-ec","if test -f /data/token; then cat /data/token; else echo kept > /data/token; echo created; fi; cat /work/input > /work/output"]
volumes:
  state:
    name: `+root+`/.volumes/db
`)
	bootPair := func(first, second string) *machine {
		m, _ := bootCard(t, "default", twoSticks(first, second, "")...)
		m.appears("USB disk usb2: ")
		return m
	}
	run := func(m *machine, dir, want string) {
		t.Helper()
		home := m.guestShell()
		at := "capybara:" + dir + "> "
		if m.bootedZsh {
			at = "root@capybara:" + dir + "# "
		}
		m.send("cd " + dir)
		m.until(at)
		m.ask(at, "timmy compose config", "name: disk-"+id[:8])
		m.send("timmy compose up")
		got := m.until(at)
		if !strings.Contains(got, "writer | "+want) || !m.bootedZsh && !strings.Contains(got, "Roomette exited with status 0") {
			t.Fatal(got)
		}
		if m.bootedZsh {
			m.ask(at, "echo status=$?", "\nstatus=0\n")
		}
		m.send("cd")
		m.until(home)
		m.leaveGuestShell()
	}
	m := bootPair(a, b)
	m.expect("mkdir /mnt/archive/shared", "")
	m.expect("write /mnt/archive/shared/input first", "")
	run(m, "/mnt/archive", "created")
	m.expect("cat "+root+"/shared/output", "first\n")
	m.expect("ls "+root+"/.volumes", "disk   4294967296  db\n")
	m.stop()

	diskTool(t, "label", a, "renamed")
	diskTool(t, "label", b, "archive")
	m = bootPair(b, a)
	m.expect("write /mnt/renamed/shared/input second", "")
	run(m, root, "kept")
	m.expect("cat /mnt/renamed/shared/output", "second\n")
	m.expect("ls /mnt/renamed/.volumes", "disk   4294967296  db\n")
	m.ask(m.guestShell(), "timmy compose -f /mnt/renamed/compose.yaml logs", "writer | kept")
	m.leaveGuestShell()
	m.expect("ls /mnt/archive", "(empty)\n")
	m.stop()
}

// Use a real full-screen application on the framebuffer. The app deliberately
// leaves the alternate screen and a hidden cursor behind when it exits.
func TestBoardConsole(t *testing.T) {
	if os.Getenv("TEST_BOARD") == "" || os.Getenv("TEST_BUSYBOX") == "" {
		t.Skip("run make test-pi4 or test-pi5")
	}
	dir := t.TempDir()
	sd, home := filepath.Join(dir, "sd.img"), filepath.Join(dir, "home.img")
	defaultDisk(t, sd)
	diskTool(t, "import-image", sd, "program", os.Getenv("TEST_BUSYBOX"))
	diskTool(t, "create", home, "16")
	putFile(t, home, "screen.sh", "printf '\\033[?1049h\\033[?25l\\033[48;5;46m  Console ready  \\033[0m\\n'\nread line\n")
	diskTool(t, "import", sd, "home", home)
	const config = "guest=native image=program files=home console=on arg=sh arg=/screen.sh"
	putFile(t, sd, "busybox.vm", config)
	port := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22", port), 1))
	socket := controlSocket(t)
	m := boot(t, "-drive", "if=sd,format=raw,file="+sd, "-qmp", "unix:"+socket+",server=on,wait=off")
	const ready = "Console ready  \x1b[0m\n"
	checkKernel(t, m.until(ready))
	q := control(t, socket)
	check := func(app bool) {
		t.Helper()
		ppm := captureScreen(t, q)
		green := bytes.Count(ppm, []byte{0, 255, 0})
		if (green > 200) != app {
			t.Fatalf("app visible=%t, %d green pixels", app, green)
		}
		// The recovery prompt uses plain text, without Zsh's colored prompt.
		if os.Getenv("TEST_HOST_SHELL") != "" {
			amber := bytes.Count(ppm, []byte{0xff, 0xcc, 0x25})
			if (amber > 640) == app {
				t.Fatalf("app visible=%t, %d header pixels", app, amber)
			}
		}
		if save := os.Getenv("TEST_SCREEN"); save != "" {
			if err := os.WriteFile(fmt.Sprintf("%s-%t.ppm", save, app), ppm, 0644); err != nil {
				t.Fatal(err)
			}
		}
	}
	check(true)
	m.detach()
	check(false)
	m.send("attach busybox")
	m.until(ready)
	check(true)
	m.send("exit")
	if got := m.until(prompt); !strings.Contains(got, "busybox exited with status 0") {
		t.Fatal(got)
	}
	check(false)
	// Stopping the application over SSH must give the local user a prompt too.
	h := newHost(t, port)
	h.login(findPrint(m.choose(secret)))
	m.expect("write busybox.vm "+config+" restart=always", "")
	h.run("start busybox")
	m.send("attach busybox")
	m.until(ready)
	check(true)
	if got := h.run("kill busybox"); got != "" {
		t.Fatalf("local output on SSH: %q", got)
	}
	m.send("pwd")
	if got := m.until(prompt); !strings.Contains(got, "Guest stopped.") {
		t.Fatal(got)
	}
	if got := m.until(prompt); !strings.Contains(got, "pwd\n/\n") {
		t.Fatal(got)
	}
	check(false)
	m.stop()
}

// The USB-C port has a controller of its own. Only the emulated Pi 4 has it,
// but the driver is the same.
func TestBoardTypeC(t *testing.T) {
	if os.Getenv("TEST_BOARD") != "pi4" {
		t.Skip("run make test-pi4")
	}
	path := controlSocket(t)
	stick := filepath.Join(t.TempDir(), "stick.img")
	usbImage(t, stick, "1024")
	m, banner := bootCard(t, "base", "-qmp", "unix:"+path+",server=on,wait=off",
		"-device", "usb-hub,bus=usb-bus.0", "-device", "usb-kbd,id=keys,port=1.1,bus=usb-bus.0",
		"-drive", "if=none,id=stick,format=raw,file="+stick, "-device", "usb-storage,drive=stick,port=1.2,bus=usb-bus.0")
	if os.Getenv("TEST_PI_USB_C") != "on" {
		m.send("keyboard")
		if got := m.until(prompt); strings.Contains(got, "USB-C") || strings.Contains(got, "  keyboard\n") {
			t.Fatal(got)
		}
		m.stop()
		return
	}
	if !strings.Contains(banner, "3 USB devices, keyboard (US layout)") {
		t.Fatal(banner)
	}
	m.appears(mounted + "1014\n")
	m.expect("write /mnt/archive/note connected", "")
	command := control(t, path)
	// The news about the disk come at any time, and end with a prompt too.
	see := func(wants ...string) {
		t.Helper()
		all := ""
		for range 4 {
			all += m.until(prompt)
			missing := false
			for _, want := range wants {
				missing = missing || !strings.Contains(all, want)
			}
			if !missing {
				return
			}
		}
		t.Fatal(all)
	}
	for i, id := range []string{"keys", "again", "last"} {
		if i != 0 {
			command("device_add", map[string]any{"driver": "usb-kbd", "id": id, "bus": "usb-bus.0", "port": "1.1"})
			see("USB keyboard connected")
		}
		pressKeys(command, "k", "e", "y", "b", "o", "a", "r", "d", "ret")
		see("  keyboard\n", "  disk\n", "USB-C  /  port ")
		command("device_del", map[string]any{"id": id})
		see("USB keyboard disconnected")
		m.expect("cat /mnt/archive/note", "connected\n")
	}
	m.stop()
}
