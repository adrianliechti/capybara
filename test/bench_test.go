//go:build integration

package test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The same boot runs twice. The first run is timed by the host's clock. With
// ACCEL=tcg a second one has the CPU's clock count instructions, 1 ns each,
// which repeats to a few percent where the times of an emulated CPU do not.
// It also traces the accesses to QEMU's devices. Those are exits to the VMM
// under KVM or HVF, which software emulation hides. Numbers are
// observations, never pass criteria.
func TestGuestBench(t *testing.T) {
	mode := os.Getenv("TEST_BENCH")
	if mode == "" {
		t.Skip("run task bench")
	}
	run := func(opts ...string) string {
		m := boot(t, opts...)
		log := m.until(prompt)
		m.stop()
		checkKernel(t, log)
		if !strings.Contains(log, "BENCH "+os.Getenv("TEST_ARCH")+" done\n") {
			t.Fatal(log)
		}
		return log
	}
	result := regexp.MustCompile(`(?m)^BENCH \S+ (\S+) (\d+) ns$`)
	times := result.FindAllStringSubmatch(run(), -1)
	if !strings.Contains(os.Getenv("QEMUFLAGS"), "-accel tcg") {
		for _, r := range times {
			fmt.Printf("%s %-8s %9s ns\n", mode, r[1], r[2])
		}
		return
	}
	path := filepath.Join(t.TempDir(), "trace")
	log := run("-icount", "shift=0,sleep=off", "-trace", "memory_region_ops_*", "-D", path)
	for i, r := range result.FindAllStringSubmatch(log, -1) {
		fmt.Printf("%s %-8s %9s instructions %9s ns\n", mode, r[1], r[2], times[i][2])
	}
	fmt.Println(regexp.MustCompile(`(?m)^.* shadow MMU: .*$`).FindString(log))
	trace, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, match := range regexp.MustCompile(`memory_region_ops_(read|write) .* name '([^']*)'`).FindAllSubmatch(trace, -1) {
		counts[string(match[2])+" "+string(match[1])]++
	}
	var names []string
	total := 0
	for name, n := range counts {
		names, total = append(names, name), total+n
	}
	slices.SortFunc(names, func(a, b string) int { return counts[b] - counts[a] })
	fmt.Println(mode, "EXITS", total)
	for _, name := range names[:min(len(names), 8)] {
		fmt.Println(mode, "EXITS", counts[name], name)
	}
}
