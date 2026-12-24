//go:build integration

package test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDynamic runs the same programs with the matching musl or glibc loader.
// The primary executable is a PIE and /bin/child is a fixed-address ELF.
func TestDynamic(t *testing.T) {
	dir := os.Getenv("TEST_DYNAMIC")
	if dir == "" {
		t.Skip("run make test-dynamic")
	}
	root := filepath.Join(dir, "root")
	elf := filepath.Join(dir, "pie")
	cgo := filepath.Join(dir, "go")
	loader := filepath.Join(root, "lib", "loader.so")
	interp, err := os.ReadFile(filepath.Join(dir, "interpreter"))
	if err != nil {
		t.Fatal(err)
	}
	arch := os.Getenv("TEST_ARCH")
	for _, program := range []string{elf, filepath.Join(root, "bin", "child"), cgo} {
		got := diskTool(t, "check-image", program, arch, loader)
		if !strings.Contains(got, "dynamic") || !strings.Contains(got, strings.TrimSpace(string(interp))) || !strings.Contains(got, "libcount.so.1") {
			t.Fatal(got)
		}
	}
	tmp := t.TempDir()
	path, files := filepath.Join(tmp, "dynamic.img"), filepath.Join(tmp, "files.img")
	image(t, "create", path, "192")
	image(t, "import-image", path, "program", elf)
	image(t, "import-image", path, "goprogram", cgo)
	diskTool(t, "--native", "create", files, "64", root)
	image(t, "import", path, "home", files)
	// The same Go ABI checks as test-native, this time with just a
	// loader on the private volume. The program has no DT_NEEDED entries.
	goPIE := os.Getenv("TEST_GO_PIE")
	if goPIE != "" {
		got := diskTool(t, "check-image", goPIE, arch, loader)
		if !strings.Contains(got, "dynamic PIE") || !strings.Contains(got, "/lib/loader.so") || strings.Contains(got, "needs ") {
			t.Fatal(got)
		}
		lib := filepath.Join(tmp, "minimal.img")
		image(t, "create", lib, "48")
		image(t, "--native", "mkdir", lib, "lib")
		image(t, "--native", "put", lib, loader, "lib/loader.so")
		image(t, "import", path, "minimal", lib)
		image(t, "import-image", path, "gopie", goPIE)
	}
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(prompt))
	free := m.free()
	const app = "write linked.vm guest=native image=program cpus=2 memory=256 env=LD_LIBRARY_PATH=/lib"
	m.expect(app, "")
	m.send("start linked")
	if got := m.until(prompt); !strings.Contains(got, "Missing ELF interpreter") {
		t.Fatal(got)
	}
	if got := m.free(); got != free {
		t.Fatalf("missing interpreter changed free memory from %d to %d KiB", free, got)
	}
	run := func(config string, wants ...string) {
		t.Helper()
		m.expect(config+" files=home", "")
		m.send("start linked")
		if got := m.until(prompt); !strings.Contains(got, "Started process") {
			t.Fatal(got)
		}
		exit := m.until(prompt)
		m.send("log linked")
		log := m.until(prompt)
		if !strings.Contains(exit, "linked exited with status 0") {
			t.Fatalf("%s\n%s", exit, log)
		}
		for _, want := range wants {
			if !strings.Contains(log, want) {
				t.Fatalf("missing %q in %s", want, log)
			}
		}
		if got := m.free(); got != free {
			t.Fatalf("dynamic program changed free memory from %d to %d KiB", free, got)
		}
		t.Log(log)
	}
	for range 2 {
		run(app, "libcount.so.1", "dynamic child ok\ndynamic parent ok\n")
	}
	run("write linked.vm guest=native image=goprogram cpus=2 memory=256 env=LD_LIBRARY_PATH=/lib", "cgo ok\n")
	if goPIE != "" {
		m.expect("write app.vm image=gopie guest=native files=minimal cpus=4 memory=512", "")
		runNative(t, m, free, "fresh")
		runNative(t, m, free, "existing")
	}
	m.stop()
}
