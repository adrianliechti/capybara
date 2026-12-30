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

func TestPipeThroughput(t *testing.T) {
	program := os.Getenv("TEST_PIPEBENCH")
	if program == "" {
		t.Skip("run make bench-pipe")
	}
	nativeProbe(t, program, 128, "all pipe transfers verified")
}

func TestScaleThroughput(t *testing.T) {
	program := os.Getenv("TEST_SCALEBENCH")
	if program == "" {
		t.Skip("run make bench-scale")
	}
	nativeProbe(t, program, 384, "all launches and calls verified")
}

func TestMemoryThroughput(t *testing.T) {
	program := os.Getenv("TEST_MEMORYBENCH")
	if program == "" {
		t.Skip("run make bench-memory")
	}
	nativeProbe(t, program, 384, "all memory patterns verified")
}

func TestFutexThroughput(t *testing.T) {
	program := os.Getenv("TEST_FUTEXBENCH")
	if program == "" {
		t.Skip("run make bench-futex")
	}
	nativeProbe(t, program, 128, "all futex handoffs verified")
}

func TestRewriteThroughput(t *testing.T) {
	program := os.Getenv("TEST_REWRITEBENCH")
	if program == "" {
		t.Skip("run make bench-rewrite")
	}
	runProbe(t, program, 128, "all rewrites verified", true)
}

func TestNativeScale(t *testing.T) {
	program := os.Getenv("TEST_SCALE")
	if program == "" {
		t.Skip("run make test-scale")
	}
	nativeProbe(t, program, 64, "scaling checks passed")
}

// Each run boots a new machine. Let the probe use up to all eight host
// CPUs. After it exits the allocator must recover every page it started with.
func nativeProbe(t *testing.T, program string, mib int, success string, args ...string) string {
	t.Helper()
	return runProbe(t, program, mib, success, false, args...)
}

func runProbe(t *testing.T, program string, mib int, success string, files bool, args ...string) string {
	t.Helper()
	dir := t.TempDir()
	disk := filepath.Join(dir, "probe.img")
	if files {
		image(t, "create", disk, "256")
	} else {
		image(t, "create", disk, "64")
	}
	image(t, "import-image", disk, "probe", program)
	vm := filepath.Join(dir, "probe.vm")
	config := fmt.Sprintf("guest=native image=probe cpus=8 memory=%d", mib)
	if files {
		config += " files=scratch"
		switch os.Getenv("TEST_WRITEBACK") {
		case "off":
			config += " writeback=off"
			t.Log("commit each write")
		case "":
			t.Log("buffer adjacent writes by default")
		case "on":
			config += " writeback=on"
			t.Log("buffer adjacent writes")
		default:
			t.Fatal("use WRITEBACK=on or WRITEBACK=off")
		}
	}
	for _, arg := range args {
		config += " arg=" + arg
	}
	if err := os.WriteFile(vm, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	image(t, "put", disk, vm, "probe.vm")
	m := withDisk(t, disk)
	if files {
		m.expect("volume create scratch 128", "")
	}
	before := m.free()
	m.send("start probe")
	if out := m.until(prompt); !strings.Contains(out, "Started process") {
		t.Fatal(out)
	}
	exit := m.until(prompt)
	m.send("log probe")
	log := m.until(prompt)
	if !strings.Contains(exit, "probe exited with status 0") || !strings.Contains(log, success) {
		t.Fatalf("exit %s\nlog %s", exit, log)
	}
	t.Log(log)
	if after := m.free(); after != before {
		t.Fatalf("free memory before %d, after %d", before, after)
	}
	m.stop()
	return log
}

func TestStandardBenchmarks(t *testing.T) {
	dir := os.Getenv("TEST_GO_BENCH")
	if dir == "" {
		t.Skip("run make bench-stdlib")
	}
	for _, group := range []struct{ pkg, names string }{
		{"runtime", "Malloc16|StackGrowth|CreateGoroutinesParallel|OSYield|MutexHandoff"},
		{"sync", "Mutex|WaitGroupAddDone"},
		{"net", "TCP4Persistent|TCP4OneShot|TCP4ConcurrentReadWrite"},
	} {
		t.Run(group.pkg, func(t *testing.T) {
			log := nativeProbe(t, filepath.Join(dir, group.pkg+".test"), 512, "\nPASS", "-test.run=^$", "-test.bench=^Benchmark("+group.names+")$")
			// The runtime measures the time between unlock and acquisition.
			// Its two ping-pong cases require at least two processors.
			handoff := "MutexHandoff/Solo"
			if os.Getenv("TEST_CPUS") != "1" {
				handoff += "|MutexHandoff/FastPingPong|MutexHandoff/SlowPingPong"
			}
			names := strings.Replace(group.names, "MutexHandoff", handoff, 1)
			for _, name := range strings.Split(names, "|") {
				pattern := regexp.MustCompile(`(?m)^Benchmark` + name + `(-[0-9]+)?\s+[1-9][0-9]*\s+[0-9.]+\s+ns/op`)
				if !pattern.MatchString(log) {
					t.Errorf("missing result for Benchmark%s", name)
				}
			}
		})
	}
}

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
