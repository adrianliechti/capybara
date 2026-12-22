// Command roomoverlay builds a Go -overlay for the experimental Roomette
// backend. The original checkout and the default build are left untouched.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) != 3 {
		log.Fatal("usage: roomoverlay ROOMETTE OUTPUT_DIR")
	}
	if err := generate(os.Args[1], os.Args[2]); err != nil {
		log.Fatal(err)
	}
}

type hook struct{ anchor, replacement string }

// Both CPU entry points must go through the bridge, even when Roomette
// translates the other ISA. Otherwise inline entries bypass invalidation.
var nativeHooks = []hook{
	{"type native struct {", "type native struct {\n\tshadow capybaraMMU"},
	{`if os.Getenv("ROOMETTE_NATIVE") != "0" && nativeAvailable() {`,
		`n.shadow.enabled = others == nil && !n.timed && os.Getenv("ROOMETTE_NATIVE") != "0" && capybaraAvailable()
	if (!n.shadow.enabled || capybaraAMD64) && os.Getenv("ROOMETTE_NATIVE") != "0" && nativeAvailable() {`},
	{`n.x86.SetClock(clock)
	if n.fast != nil {`, `n.x86.SetClock(clock)
	if n.shadow.enabled {
		if !capybaraAMD64 {
			n.x86.EnableNative()
			n.ref.SetForeign(n.x86.Stored)
		}
	} else if n.fast != nil {`},
	{"func (n *native) run(cpu, regs uint64) uint64 {", `func (n *native) run(cpu, regs uint64) uint64 {
	if n.shadow.enabled {
		if !capybaraAMD64 { return n.runCapybara(cpu, regs) }
		n.shadow.translated = true
	}`},
	{"func (n *native) runX64(cpu, regs uint64) uint64 {", `func (n *native) runX64(cpu, regs uint64) uint64 {
	if n.shadow.enabled {
		if capybaraAMD64 { return n.runCapybara(cpu, regs) }
		n.shadow.translated = true
		return n.runX86(cpu, regs)
	}`},
	{"mask = n.ref.SetISA(mask)", `if n.shadow.enabled && !capybaraAMD64 {
		// The direct path only saves FP and AdvSIMD registers.
		mask &^= a64.IsaSVE
	}
	mask = n.ref.SetISA(mask)`},
	{"n.ref.FlushSpace(pgd, start, end)", `if n.shadow.enabled {
		n.shadow.flush(base, pgd, start, end)
	}
	n.ref.FlushSpace(pgd, start, end)`},
}

const nativeFor = "nativeFor := func(v *vcpu) {"

func patch(path string, hooks ...hook) ([]byte, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	code := string(body)
	for _, h := range hooks {
		if strings.Count(code, h.anchor) != 1 {
			return nil, fmt.Errorf("unsupported Roomette version in %s, expected one %q", path, h.anchor)
		}
		code = strings.Replace(code, h.anchor, h.replacement, 1)
	}
	return []byte(code), nil
}

func generate(checkout, dir string) error {
	root, err := filepath.Abs(checkout)
	if err != nil {
		return err
	}
	out, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	// The bridge imports a Roomette internal package. Keep its source
	// outside Capybara's package tree, even for go mod tidy.
	bridge, err := filepath.Abs("guest/_roomette/capybara_mmu.go")
	if err != nil {
		return err
	}
	if _, err := os.Stat(bridge); err != nil {
		return err
	}
	src, err := os.Stat(root)
	if err != nil {
		return err
	}
	if dst, err := os.Stat(out); err == nil && os.SameFile(src, dst) {
		return fmt.Errorf("overlay output would overwrite Roomette sources in %s", root)
	}

	// Check every hook before writing any generated file.
	native := filepath.Join(root, "native.go")
	run := filepath.Join(root, "run.go")
	nativeCode, err := patch(native, nativeHooks...)
	if err != nil {
		return err
	}
	runCode, err := patch(run, hook{nativeFor, nativeFor + "\n\t\tif v.tier.shadow.enabled { return }"})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0755); err != nil {
		return err
	}
	replace := map[string]string{
		native:                                 filepath.Join(out, "native.go"),
		run:                                    filepath.Join(out, "run.go"),
		filepath.Join(root, "capybara_mmu.go"): bridge,
	}
	if err := os.WriteFile(replace[native], nativeCode, 0644); err != nil {
		return err
	}
	if err := os.WriteFile(replace[run], runCode, 0644); err != nil {
		return err
	}
	overlay, err := json.Marshal(struct{ Replace map[string]string }{replace})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, "overlay.json"), overlay, 0644)
}
