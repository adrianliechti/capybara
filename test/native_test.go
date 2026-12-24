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
	"strings"
	"testing"
	"time"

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
	m.expect("cat private", "hidden\n")
	m.stop()
	home := filepath.Join(t.TempDir(), "home.img")
	image(t, "export", path, "home", home)
	image(t, "--native", "check", home)
	if data := image(t, "--native", "cat", home, "persistent"); data != "first" {
		t.Fatalf("exported application data %q", data)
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
