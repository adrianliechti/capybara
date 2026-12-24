//go:build integration

package test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pythonDisk(t *testing.T, dir string) (string, string) {
	t.Helper()
	tmp := t.TempDir()
	path := filepath.Join(tmp, "python.img")
	lib := filepath.Join(tmp, "library.img")
	image(t, "create", path, "256")
	image(t, "import-image", path, "program", filepath.Join(dir, "python.elf"))
	copyImage(t, filepath.Join(dir, "library.img"), lib)
	return path, lib
}

func TestPython(t *testing.T) {
	dir := os.Getenv("TEST_PYTHON")
	if dir == "" {
		t.Skip("run make test-python")
	}
	path, lib := pythonDisk(t, dir)
	image(t, "--native", "put", lib, "native/python/check.py", "check.py")
	image(t, "import", path, "library", lib)
	image(t, "put", path, "native/python/python.vm", "python.vm")
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(prompt))
	m.send("attach python")
	if banner := m.until(">>> "); !strings.Contains(banner, "Python 3.15.3") {
		t.Fatal(banner)
	}
	m.send("print(6 * 7)")
	if result := m.until(">>> "); !strings.Contains(result, "42\n") {
		t.Fatal(result)
	}
	m.send("exit()")
	if exit := m.until(prompt); !strings.Contains(exit, "python exited with status 0") {
		t.Fatal(exit)
	}
	free := m.free()
	m.expect("write python.vm guest=native image=program files=library cpus=2 memory=512 env=PYTHONHOME=/install arg=-B arg=-u arg=/check.py", "")
	for _, want := range []string{"1", "2"} {
		m.send("start python")
		if start := m.until(prompt); !strings.Contains(start, "Started process") {
			t.Fatal(start)
		}
		exit := m.until(prompt)
		m.send("log python")
		log := m.until(prompt)
		if !strings.Contains(exit, "python exited with status 0") || !strings.Contains(log, "python ok "+want+"\n") {
			t.Fatalf("%s\n%s", exit, log)
		}
		t.Log(log)
		if now := m.free(); now != free {
			t.Fatalf("Python changed free memory from %d to %d KiB", free, now)
		}
	}
	m.stop()
	after := filepath.Join(t.TempDir(), "after.img")
	image(t, "export", path, "library", after)
	image(t, "--native", "check", after)
	if got := image(t, "--native", "cat", after, "result.json"); got != `{"count": 2}` {
		t.Fatalf("persisted JSON %q", got)
	}
}
