//go:build integration

package test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

// Expose one service through QEMU on an ephemeral host loopback port.
func nativeForward(t *testing.T) string {
	t.Helper()
	if os.Getenv("NETWORK") != "on" {
		return ""
	}
	port := freePort(t)
	forward := fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:8182", port)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", forward, 1))
	return fmt.Sprintf("http://127.0.0.1:%d/", port)
}

func checkNativeHTTP(t *testing.T, url string) {
	t.Helper()
	client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	for i := range 2 {
		content := bytes.Repeat([]byte{0, byte(i), 255, 42}, 40000)
		resp, err := client.Post(url, "application/octet-stream", bytes.NewReader(content))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || !bytes.Equal(body, content) {
			t.Fatalf("forwarded request %d returned %d, %d bytes, %v", i, resp.StatusCode, len(body), err)
		}
	}
}

func TestBun(t *testing.T) {
	elf := os.Getenv("TEST_BUN")
	if elf == "" {
		t.Skip("run make test-bun BUN_ELF=/path/to/static/bun")
	}
	data, err := os.ReadFile(elf)
	if err != nil {
		t.Fatal(err)
	}
	cpu := uint64(vm.MachineARM64)
	if os.Getenv("TEST_ARCH") == "amd64" {
		cpu = vm.MachineAMD64
	}
	var exe vm.Image
	if !exe.ParseMachine(data, cpu) {
		t.Fatal("Bun needs a static Linux ELF for the selected CPU that fits the user address windows")
	}
	path := filepath.Join(t.TempDir(), "bun.img")
	image(t, "create", path, "512")
	image(t, "import-image", path, "program", elf)
	scripts := filepath.Join(t.TempDir(), "scripts.img")
	diskTool(t, "create", scripts, "64")
	image(t, "put", scripts, "native/bun/server.ts", "server.ts")
	image(t, "import", path, "scripts", scripts)
	url := nativeForward(t)
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(prompt))
	free := m.free()
	run := func(args, want string) {
		t.Helper()
		m.expect("write bun.vm image=program guest=native files=scripts cpus=2 memory=512 env=NO_COLOR=1 "+args, "")
		m.send("start bun")
		if got := m.until(prompt); !strings.Contains(got, "Started process") {
			t.Fatal(got)
		}
		exit := m.until(prompt)
		m.send("log bun")
		log := m.until(prompt)
		matches := strings.Contains(log, want)
		if args == "arg=--version" {
			matches = regexp.MustCompile(`(?m)^\d+\.\d+\.\d+\b`).MatchString(log)
		}
		if !strings.Contains(exit, "bun exited with status 0") || !matches {
			t.Fatalf("Bun exit %s\nlog %s", exit, log)
		}
		t.Log(log)
		if got := m.free(); got != free {
			t.Fatalf("free memory changed from %d KiB to %d KiB", free, got)
		}
	}
	run("arg=--version", "")
	run("arg=-e arg=console.log('bun-ok',6*7)", "bun-ok 42\n")
	run("arg=-e arg=Bun.write('/tmp/data','capybara').then(()=>Bun.file('/tmp/data').text()).then(x=>setTimeout(()=>console.log('file',x),10))", "file capybara\n")
	run("arg=-e arg=globalThis.s=Bun.serve({hostname:'127.0.0.1',port:0,fetch:()=>Response.json(42)});fetch(s.url).then(r=>r.json()).then(x=>console.log('http',x)).finally(()=>s.stop(true))", "http 42\n")
	run("arg=-e arg=console.log('spawn',Bun.spawnSync([process.execPath,'-e','console.log(42)']).stdout.toString().trim())", "spawn 42\n")
	run("arg=-e arg=globalThis.p=Bun.spawn([process.execPath,'-e','console.log(42)']);Promise.all([p.exited,Bun.readableStreamToText(p.stdout)]).then(x=>console.log('async',x[0],x[1].trim()))", "async 0 42\n")
	// Install a TypeScript entry point, then run it in a fresh process.
	run(`arg=-e arg=Bun.write('/main.ts',"console.log('typescript',(<number>7)*6)").then(()=>console.log('saved'))`, "saved\n")
	run("arg=/main.ts", "typescript 42\n")
	if url != "" {
		m.expect("write bun.vm image=program guest=native files=scripts cpus=2 memory=512 forward=8182:8182 env=PORT=8182 env=NO_COLOR=1 arg=/server.ts", "")
		m.send("start bun")
		m.until(prompt)
		m.send("attach bun")
		m.until("listening on 8182\n")
		checkNativeHTTP(t, url)
		m.key(3)
		if got := m.until(prompt); !strings.Contains(got, "server stopped\n") || !strings.Contains(got, "bun exited with status 0") {
			t.Fatal(got)
		}
		if got := m.free(); got != free {
			t.Fatalf("free memory changed from %d KiB to %d KiB", free, got)
		}
	}
	m.stop()
}

func TestRust(t *testing.T) {
	elf := os.Getenv("TEST_RUST")
	if elf == "" {
		t.Skip("run make test-rust")
	}
	path := filepath.Join(t.TempDir(), "rust.img")
	image(t, "create", path, "128")
	image(t, "import-image", path, "program", elf)
	tools := filepath.Join(t.TempDir(), "tools.img")
	if root := os.Getenv("TEST_RUST_ROOT"); root != "" {
		diskTool(t, "--native", "create", tools, "32", root)
	} else {
		diskTool(t, "create", tools, "32")
	}
	image(t, "--native", "mkdir", tools, "bin")
	image(t, "--native", "put", tools, os.Getenv("TEST_NATIVE"), "bin/helper")
	image(t, "import", path, "tools", tools)
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(prompt))
	free := m.free()
	m.expect("write rust.vm image=program guest=native cpus=4 files=tools arg=helper", "")
	m.send("start rust")
	if got := m.until(prompt); !strings.Contains(got, "Started process") {
		t.Fatal(got)
	}
	exit := m.until(prompt)
	m.send("log rust")
	log := m.until(prompt)
	if !strings.Contains(exit, "rust exited with status 0") || !strings.Contains(log, "Go helper ok\nrust ok\n") {
		t.Fatalf("Rust exit %s\nlog %s", exit, log)
	}
	if got := m.free(); got != free {
		t.Fatalf("free memory changed from %d KiB to %d KiB", free, got)
	}
	m.stop()
}

func runNative(t *testing.T, m *machine, free int, want string) {
	t.Helper()
	m.send("start app")
	got := m.until(prompt)
	if !strings.Contains(got, "Started process") {
		t.Fatal(got)
	}
	exit := m.until(prompt)
	m.send("log app")
	log := m.until(prompt)
	if !strings.Contains(exit, "app exited with status 0") || !strings.Contains(log, "abi ok\n"+want+" disk\nfiles ok\npaths ok\nmappings ok\npipes ok\nexec ok\nsignals ok\npreemption ok\nprofile ok\nUnix sockets ok\nnetwork ok\nhttps ok\nnative ok") {
		t.Fatalf("native exit %s\nlog %s", exit, log)
	}
	if got := m.free(); got != free {
		t.Fatalf("free memory changed from %d KiB to %d KiB", free, got)
	}
}

// Stop the emulator while the mount is live. Inspect the raw volume
// from the host so a fresh mount cannot hide a stale read cache.
func TestNativeWriteback(t *testing.T) {
	elf := os.Getenv("TEST_NATIVE")
	if elf == "" {
		t.Skip("run make test-native")
	}
	for _, mode := range []string{"exit", "sparse", "idle", "busy", "append"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "outer.img")
			image(t, "create", path, "128")
			image(t, "import-image", path, "program", elf)
			m := withDisk(t, path)
			if mode == "sparse" {
				// A 12 GiB allocation map leaves only 64 KiB of transfer
				// space in the last mount block. Only written chunks take
				// space on the 128 MiB backing disk.
				m.expect("volume create home 12288", "")
			} else {
				m.expect("volume create home 64", "")
			}
			m.expect("write writer.vm guest=native image=program files=home cpus=4 arg=writeback arg="+mode, "")
			free := m.free()
			m.send("start writer")
			if out := m.until(prompt); !strings.Contains(out, "Started process") {
				t.Fatal(out)
			}
			if mode == "exit" || mode == "sparse" {
				if exit := m.until(prompt); !strings.Contains(exit, "writer exited with status 0") {
					m.send("log writer")
					t.Fatal(exit, m.until(prompt))
				}
				if m.free() != free {
					t.Fatal("writeback retained memory")
				}
				m.stop()
			} else {
				m.send("attach writer")
				switch mode {
				case "append":
					m.until("other file synced\n")
				case "idle":
					m.until("timer elapsed\n")
				case "busy":
					m.until("writing pages\n")
					time.Sleep(9 * time.Millisecond)
				}
				if err := m.cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				m.cmd.Wait()
			}
			home := filepath.Join(dir, "home.img")
			image(t, "check", path)
			image(t, "export", path, "home", home)
			diskTool(t, "--native", "check", home)
			raw := []byte(diskTool(t, "--native", "cat", home, "record"))
			if mode == "append" {
				if got := diskTool(t, "--native", "cat", home, "other"); got != "durable" {
					t.Fatalf("lost synced file: %q", got)
				}
				prefix := bytes.Repeat([]byte{'a'}, (1<<20)-17)
				if !bytes.Equal(raw, prefix) && !bytes.Equal(raw, append(prefix, bytes.Repeat([]byte{'b'}, 507)...)) {
					t.Fatalf("bad append after abrupt stop: %d bytes, %d zeros", len(raw), bytes.Count(raw, []byte{0}))
				}
				return
			}
			if len(raw) != 2<<20+256<<10 {
				t.Fatal("wrong file length", len(raw))
			}
			const page = 4096
			for i := 0; i < len(raw)/page; i++ {
				var want byte
				if i < 14 {
					want = byte(i + 1)
				}
				if mode == "busy" && i >= 64 {
					want = raw[i*page]
					if want == 0 {
						t.Fatal("lost completed range", i)
					}
				}
				if !bytes.Equal(raw[i*page:(i+1)*page], bytes.Repeat([]byte{want}, page)) {
					t.Fatal("stale or torn page", i)
				}
			}
		})
	}
}

// Retain clean pages across successive opens. Replace the volume with
// a clone in the same slot, then rewrite again. A stale page can give
// the right new data but the wrong CRC, so verify both disks offline.
func TestNativeReadCache(t *testing.T) {
	elf := os.Getenv("TEST_NATIVE")
	if elf == "" {
		t.Skip("run make test-native")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "outer.img")
	image(t, "create", path, "160")
	image(t, "import-image", path, "program", elf)
	m := withDisk(t, path)
	m.expect("volume create home 64", "")
	for _, mode := range []string{"seed", "original", "change", "changed"} {
		m.expect("write "+mode+".vm guest=native image=program files=home writeback=on arg=readcache arg="+mode, "")
	}
	run := func(mode string) {
		t.Helper()
		free := m.free()
		m.send("start " + mode)
		if got := m.until(prompt); !strings.Contains(got, "Started process") {
			t.Fatal(got)
		}
		exit := m.until(prompt)
		m.send("log " + mode)
		log := m.until(prompt)
		if !strings.Contains(exit, mode+" exited with status 0") || !strings.Contains(log, "cache ok") {
			t.Fatal(mode, exit, log)
		}
		if m.free() != free {
			t.Fatal("retained allocated pages", mode)
		}
	}
	run("seed")
	run("original")
	m.expect("volume clone home backup", "")
	run("original")
	run("change")
	run("changed")
	m.expect("volume rm home", "")
	m.expect("volume clone backup home", "")
	run("original")
	run("change")
	run("changed")
	m.stop()
	image(t, "check", path)
	for _, name := range []string{"backup", "home"} {
		vol := filepath.Join(dir, name+".img")
		image(t, "export", path, name, vol)
		diskTool(t, "--native", "check", vol)
	}
}

func TestNative(t *testing.T) {
	elf := os.Getenv("TEST_NATIVE")
	if elf == "" {
		t.Skip("run make test-native")
	}
	path := filepath.Join(t.TempDir(), "apps.img")
	image(t, "create", path, "256")
	image(t, "import-image", path, "program", elf)
	raw := make([]byte, 8<<20)
	copy(raw, "existing data, not an empty WFS2 disk")
	raw[len(raw)-1] = 123
	input := filepath.Join(t.TempDir(), "before.img")
	if err := os.WriteFile(input, raw, 0600); err != nil {
		t.Fatal(err)
	}
	image(t, "import", path, "unrelated", input)
	url := nativeForward(t)
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(prompt))
	m.expect("write private hidden", "")
	m.expect("volume create home 96", "")
	free := m.free()
	failedMount := func(volume string) {
		t.Helper()
		m.expect("write bad.vm image=program guest=native files="+volume, "")
		m.send("start bad")
		if text := m.until(prompt); !strings.Contains(text, "files needs an unused") {
			t.Fatal(text)
		}
	}
	failedMount("unrelated")
	failedMount("absent")
	m.expect("write hold.vm image=program guest=native files=home", "")
	m.send("start hold")
	m.until(prompt)
	m.send("attach hold")
	m.until("waiting for interrupt\n")
	m.detach()
	failedMount("home")
	m.expect("write isolate.vm image=program guest=native arg=--port=123 arg=hello env=HELLO=a=b env=HOME=/tmp env=EMPTY=", "")
	m.send("start isolate")
	m.until(prompt)
	if text := m.until(prompt); !strings.Contains(text, "isolate exited with status 0") {
		m.send("log isolate")
		t.Fatalf("isolation failed %s\n%s", text, m.until(prompt))
	}
	m.send("attach hold")
	m.until("waiting for interrupt\n")
	m.key(3)
	if text := m.until(prompt); !strings.Contains(text, "interrupted\n") || !strings.Contains(text, "hold exited with status 0") {
		t.Fatal(text)
	}
	if now := m.free(); now != free {
		t.Fatalf("mount or signal leaked memory %d -> %d", free, now)
	}
	m.expect("write terminal.vm image=program guest=native", "")
	m.send("start terminal")
	m.until(prompt)
	m.send("attach terminal")
	m.until("enter line\n")
	for _, ch := range []byte("abx\x7fc\r\x04") {
		m.key(ch)
	}
	if got := m.until("raw mode\n"); !strings.Contains(got, "abx\b \bc\n") {
		t.Fatal(got)
	}
	m.key(3)
	m.key(13)
	if got := m.until(prompt); !strings.HasPrefix(got, "terminal ok\n") || !strings.Contains(got, "terminal exited with status 0") {
		t.Fatal(got)
	}
	if now := m.free(); now != free {
		t.Fatalf("terminal leaked memory %d -> %d", free, now)
	}
	if url != "" {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			if _, err := w.Write(data); err != nil {
				t.Error(err)
			}
		}))
		defer server.Close()
		m.expect("write wire.vm image=program guest=native forward=8182:8182", "")
		m.send("start wire")
		m.until(prompt)
		m.send("attach wire")
		m.until("send test URL\n")
		m.send(guestURL(server))
		m.until("accepting requests\n")
		checkNativeHTTP(t, url)
		m.send("done")
		if text := m.until(prompt); !strings.Contains(text, "wire ok\n") || !strings.Contains(text, "wire exited with status 0") {
			t.Fatal(text)
		}
	}
	m.expect("write app.vm image=program guest=native", "")
	runNative(t, m, free, "fresh")
	runNative(t, m, free, "fresh")
	m.expect("write app.vm image=program guest=native files=home cpus=4", "")
	runNative(t, m, free, "fresh")
	runNative(t, m, free, "existing")
	m.expect("write app.vm image=program guest=native files=home cpus=4 writeback=on", "")
	runNative(t, m, free, "existing")
	m.expect("cat private", "hidden\n")
	m.stop()
	home := filepath.Join(t.TempDir(), "home.img")
	image(t, "export", path, "home", home)
	image(t, "--native", "check", home)
	if data := image(t, "--native", "cat", home, "persistent"); data != "first" {
		t.Fatalf("exported application data %q", data)
	}
	pages := bytes.Repeat([]byte{37}, 3*4096)
	pages[4096]++
	if data := image(t, "--native", "cat", home, "pages"); data != string(pages) {
		t.Fatal("lost aligned rewrite on remount")
	}
	if files := image(t, "--native", "ls", home); strings.Contains(files, ".open-") {
		t.Fatalf("unlinked names left on the volume\n%s", files)
	}
	output := filepath.Join(t.TempDir(), "after.img")
	image(t, "export", path, "unrelated", output)
	got, err := os.ReadFile(output)
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("unrecognized disk contents changed %v", err)
	}
}

func TestNativeConsole(t *testing.T) {
	elf := os.Getenv("TEST_NATIVE")
	if elf == "" {
		t.Skip("run make test-native")
	}
	path := filepath.Join(t.TempDir(), "console.img")
	image(t, "create", path, "128")
	image(t, "import-image", path, "program", elf)
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(prompt))
	const ready = "waiting for interrupt\n"
	const config = "write hold.vm image=program guest=native console=on"
	m.expect("write second.vm image=program guest=native console=on", "")
	m.expect(config+" arg=capybara autostart=on restart=always", "")
	m.send("reboot")
	if got := m.until(ready); !strings.Contains(got, "Starting hold...") {
		t.Fatal(got)
	}
	m.detach()
	m.send("ps")
	if got := m.until(prompt); strings.Count(got, "hold") != 1 || strings.Contains(got, "second") {
		t.Fatal(got)
	}
	m.send("attach hold")
	m.until(ready)
	m.key(3) // the test program handles Ctrl-C and exits successfully
	m.until("after a clean exit.\n")
	m.send("write unexpected input") // during the delay there is no shell
	if got := m.until(ready); strings.Contains(got, prompt) {
		t.Fatal(got)
	}
	m.key(stopKey)
	if got := m.until(prompt); !strings.Contains(got, "Guest stopped.") {
		t.Fatal(got)
	}
	m.send("ls")
	if got := m.until(prompt); strings.Contains(got, "unexpected") {
		t.Fatal(got)
	}
	const idle = "ID  NAME      CPU ms  MEMORY KiB  CPU  ADDRESS\n"
	m.expect("ps", idle)
	// Console ownership alone must allow a clean exit.
	m.expect(config+" arg=dumb env=TERM=dumb", "")
	m.send("reboot")
	m.until(ready)
	m.key(3)
	if got := m.until(prompt); !strings.Contains(got, "hold exited with status 0") {
		t.Fatal(got)
	}
	m.expect("ps", idle)
	m.expect("rm hold.vm", "")
	m.expect("rm second.vm", "")
	// These codes have special meanings for the launcher and Ctrl-], but
	// a native program can return either as an ordinary error.
	for _, code := range []string{"3", "130"} {
		m.expect("write status.vm guest=native image=program console=on restart=on arg="+code, "")
		m.send("reboot")
		m.until("status exited with status " + code + "\n")
		m.until("status starts again in 1 s, after an error.\n")
		if code == "3" {
			m.key(stopKey)
			m.until(prompt)
		} else {
			m.key(detachKey)
			m.until(prompt)
			m.expect("kill status", "")
		}
		m.expect("ps", idle)
	}
	m.stop()
}

// A small volume takes the free space of a disk that is much larger, and keeps
// its files. The memory for its maps comes back.
func TestNativeGrow(t *testing.T) {
	elf := os.Getenv("TEST_NATIVE")
	if elf == "" {
		t.Skip("run make test-native")
	}
	path := filepath.Join(t.TempDir(), "apps.img")
	image(t, "create", path, "32768")
	image(t, "import-image", path, "program", elf)
	// A populated 8 MiB volume has only the WFS2 home, no inner store.
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "persistent"), []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	tiny := filepath.Join(t.TempDir(), "tiny.img")
	diskTool(t, "--native", "create", tiny, "8", root)
	image(t, "import", path, "tiny", tiny)
	home, err := os.ReadFile(tiny)
	if err != nil {
		t.Fatal(err)
	}
	// A 10 MiB image has another two MiB of padding, still no store.
	if err := os.Truncate(tiny, 10<<20); err != nil {
		t.Fatal(err)
	}
	image(t, "import", path, "padded", tiny)
	// Leave imported data alone, even with valid superblocks or a
	// valid home followed by a damaged store for larger files.
	bad := []struct {
		name string
		head []byte
		fill byte
	}{
		{"zeros", nil, 0},
		{"raw", nil, 1},
		{"damaged", home[:2*fs.BlockSize], 1},
		{"badstore", home, 1},
	}
	raw := filepath.Join(t.TempDir(), "raw.img")
	for _, disk := range bad {
		data := bytes.Repeat([]byte{disk.fill}, 16<<20)
		copy(data, disk.head)
		if err := os.WriteFile(raw, data, 0600); err != nil {
			t.Fatal(err)
		}
		image(t, "import", path, disk.name, raw)
	}
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(prompt))
	m.expect("volume create home 96", "")
	free := m.free()
	size := func(name string) int {
		t.Helper()
		m.send("volume")
		text := m.until(prompt)
		match := regexp.MustCompile(name + ` +(\d+) MiB`).FindStringSubmatch(text)
		if match == nil {
			t.Fatal(text)
		}
		n, _ := strconv.Atoi(match[1])
		return n
	}
	m.expect("write app.vm image=program guest=native files=home cpus=4", "")
	runNative(t, m, free, "fresh")
	if n := size("home"); n != 96 {
		t.Fatalf("%d MiB without grow", n)
	}
	m.expect("write app.vm image=program guest=native files=home grow=on cpus=4", "")
	runNative(t, m, free, "existing")
	large := size("home")
	if large < 31<<10 || large > 32<<10-512 {
		t.Fatalf("grew to %d MiB", large)
	}
	runNative(t, m, free, "existing")
	if n := size("home"); n != large {
		t.Fatalf("%d MiB, then %d", large, n)
	}
	for _, name := range []string{"tiny", "padded"} {
		m.expect("write app.vm image=program guest=native files="+name+" grow=on cpus=4", "")
		runNative(t, m, free, "existing")
		if n := size(name); n < 31<<10 {
			t.Fatalf("%s grew to %d MiB", name, n)
		}
	}
	for _, disk := range bad {
		m.expect("write app.vm image=program guest=native files="+disk.name+" grow=on", "")
		m.send("start app")
		if text := m.until(prompt); !strings.Contains(text, "files needs an unused") {
			t.Fatal(text)
		}
		if n := size(disk.name); n != 16 {
			t.Fatalf("changed %s to %d MiB", disk.name, n)
		}
	}
	m.stop()
}

func TestBusyBox(t *testing.T) {
	elf := os.Getenv("TEST_BUSYBOX")
	if elf == "" {
		t.Skip("run make test-busybox")
	}
	path := filepath.Join(t.TempDir(), "busybox.img")
	image(t, "create", path, "128")
	image(t, "import-image", path, "program", elf)
	files := filepath.Join(t.TempDir(), "files.img")
	diskTool(t, "create", files, "32")
	image(t, "--native", "put", files, "native/busybox.sh", "check.sh")
	image(t, "import", path, "files", files)
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(prompt))
	free := m.free()
	m.expect("write busybox.vm image=program guest=native files=files arg=sh arg=/check.sh", "")
	m.send("start busybox")
	if got := m.until(prompt); !strings.Contains(got, "Started process") {
		t.Fatal(got)
	}
	exit := m.until(prompt)
	m.send("log busybox")
	log := m.until(prompt)
	if !strings.Contains(exit, "busybox exited with status 0") || !strings.Contains(log, "busybox ok\n") {
		t.Fatalf("BusyBox exit %s\nlog %s", exit, log)
	}
	t.Log(log)
	if got := m.free(); got != free {
		t.Fatalf("free memory changed from %d KiB to %d KiB", free, got)
	}
	m.stop()
}
