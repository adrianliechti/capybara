package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Use a temporary stand-in for Roomette so that host tests also work
// with just the Capybara checkout.
func TestOverlay(t *testing.T) {
	t.Chdir("../..")
	src := t.TempDir()
	out := filepath.Join(t.TempDir(), "overlay")
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(dir, name string) string {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	var native string
	for _, h := range nativeHooks {
		native += h.anchor + "\n"
	}
	write("native.go", native)
	for _, run := range []string{"", nativeFor + nativeFor} {
		write("run.go", run)
		if err := generate(src, out); err == nil || !strings.Contains(err.Error(), "unsupported Roomette") {
			t.Fatalf("accepted missing or ambiguous entry hook: %v", err)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Fatal("published a partial overlay")
		}
	}
	write("run.go", nativeFor)
	if err := generate(src, src); err == nil {
		t.Fatal("accepted Roomette checkout as output")
	}
	if err := generate(src, out); err != nil {
		t.Fatal(err)
	}
	if read(src, "native.go") != native || read(src, "run.go") != nativeFor {
		t.Fatal("modified original sources")
	}
	if strings.Count(read(out, "native.go"), "n.runCapybara(") != 2 ||
		!strings.Contains(read(out, "run.go"), "v.tier.shadow.enabled") ||
		!strings.Contains(read(out, "overlay.json"), "capybara_mmu.go") {
		t.Fatal("incomplete Roomette overlay")
	}
}
