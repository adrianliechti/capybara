//go:build integration

package test

import (
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"go/version"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Use the real Linux test binaries. Keep their working directories, mounts
// and file tables independent, even when several run on the same boot.
type suite struct {
	name, config, success string
	goCases               string
}

func runSuites(t *testing.T, path string, tests []suite) {
	t.Helper()
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(prompt))
	free := m.free()
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parent := m.t
			m.t = t
			defer func() { m.t = parent }()
			m.expect("write suite.vm guest=native cpus=4 memory=512 "+test.config, "")
			m.send("start suite")
			if out := m.until(prompt); !strings.Contains(out, "Started process") {
				t.Fatal(out)
			}
			exit := m.until(prompt)
			m.send("log suite")
			log := m.until(prompt)
			if !strings.Contains(exit, "suite exited with status 0") || !strings.Contains(log, test.success) || strings.Contains(log, "no tests to run") {
				t.Fatalf("%s\n%s", exit, log)
			}
			test.report(t, log)
		})
		// Python's multiprocessing resource tracker can remain alive
		// until it sees the last pipe close during interpreter teardown.
		now := m.free()
		if now != free {
			m.send("ps")
			running := m.until(prompt)
			deadline := time.Now().Add(5 * time.Second)
			for now != free && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
				now = m.free()
			}
			if now != free {
				t.Fatalf("%s changed free memory from %d KiB to %d KiB\n%s", test.name, free, now, running)
			}
			t.Logf("%s finished cleanup after parent exit\n%s", test.name, running)
		}
	}
	m.stop()
}

// Check every requested Go name, including skips. The log is a bounded
// ring, so a truncated run must not masquerade as a smaller passing one.
func (test suite) report(t *testing.T, log string) {
	t.Helper()
	if test.goCases != "" {
		passed, skipped := 0, 0
		for _, name := range strings.Split(test.goCases, "|") {
			switch {
			case strings.Contains(log, "\n--- PASS: Test"+name+" "):
				passed++
			case strings.Contains(log, "\n--- SKIP: Test"+name+" "):
				t.Logf("Test%s skipped", name)
				skipped++
			default:
				t.Fatalf("missing result for Test%s\n%s", name, log)
			}
		}
		if passed == 0 {
			t.Fatal(log)
		}
		t.Logf("%d top-level tests passed, %d skipped", passed, skipped)
		return
	}
	for line := range strings.Lines(log) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Ran ") && test.success == "\nOK" {
			var total, skipped int
			if _, err := fmt.Sscanf(line, "Ran %d tests in", &total); err != nil || total < 1 {
				t.Fatal(log)
			}
			_, rest, _ := strings.Cut(log, "\nOK")
			if rest, _, _ = strings.Cut(rest, "\n"); rest != "" {
				if _, err := fmt.Sscanf(rest, " (skipped=%d)", &skipped); err != nil || skipped >= total {
					t.Fatal(log)
				}
			}
			t.Logf("%d tests passed, %d skipped", total-skipped, skipped)
			return
		}
		if strings.HasPrefix(line, "Test pipe_subprocess.rs success") {
			t.Log(line)
			return
		}
		if rest, ok := strings.CutPrefix(line, "test result: ok. "); ok {
			if strings.HasPrefix(rest, "0 passed") {
				t.Fatal(log)
			}
			t.Log(line)
			return
		}
		if number, ok := strings.CutSuffix(line, " pass"); ok {
			if n, err := strconv.Atoi(number); err == nil && n > 0 {
				t.Logf("%d tests passed", n)
				return
			}
		}
	}
	t.Fatal(log)
}

func TestPythonStdlib(t *testing.T) {
	dir := os.Getenv("TEST_PYTHON_STDLIB")
	if dir == "" {
		t.Skip("run make test-python-stdlib")
	}
	path, lib := pythonDisk(t, dir)
	// test_poll invokes a shell loop, and several tests open __file__
	// or run a separate script with an isolated (-I) interpreter.
	image(t, "--native", "mkdir", lib, "bin")
	for _, name := range []string{"sh", "sleep"} {
		image(t, "--native", "put", lib, os.Getenv("TEST_APPLETS"), "bin/"+name)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "test"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		image(t, "--native", "put", lib, filepath.Join(dir, "test", e.Name()), e.Name())
	}
	image(t, "import", path, "library", lib)
	var tests []suite
	for _, group := range []struct{ name, modules string }{
		{"poll", "test_epoll test_poll test_select test.test_errno"},
		{"selectors", "test.test_selectors"},
		{"servers", "test.test_socketserver"},
		{"threads", "test.test_fork1 test.test_threading_local test.test_queue test.test_sched"},
		{"signals", "test_signal.GenericTests test_signal.PosixTests test_signal.WakeupFDTests test_signal.PendingSignalsTests"},
		{"timers", "test_signal.WakeupSignalTests test_signal.WakeupSocketSignalTests test_signal.SiginterruptTest test_signal.ItimerTest test_signal.RaiseSignalTest"},
		{"files", "test.test_fcntl test_tempfile"},
		{"sqlite", "test.test_sqlite3.test_dbapi test.test_sqlite3.test_transactions test.test_sqlite3.test_userfunctions test.test_sqlite3.test_backup"},
		{"json", "test.test_json.test_decode test.test_json.test_dump test.test_json.test_float test.test_json.test_enum test.test_json.test_indent test.test_json.test_default test.test_json.test_unicode"},
		{"data", "test.test_base64 test.test_ipaddress test.test_gzip test.test_zlib"},
	} {
		config := "image=program files=library env=PYTHONHOME=/install arg=-u arg=-B arg=-S arg=-m arg=unittest"
		for _, module := range strings.Fields(group.modules) {
			config += " arg=" + module
		}
		tests = append(tests, suite{name: group.name, config: config, success: "\nOK"})
	}
	runSuites(t, path, tests)
}

func TestGoStdlib(t *testing.T) {
	dir := os.Getenv("TEST_GO_STDLIB")
	if dir == "" {
		t.Skip("run make test-go-stdlib")
	}
	path := filepath.Join(t.TempDir(), "go.img")
	image(t, "create", path, "512")
	info, err := buildinfo.ReadFile(filepath.Join(dir, "os.test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Log(info.GoVersion)
	// ReaddirSmallSeek needs three entries in this exact directory.
	data := filepath.Join(t.TempDir(), "data.img")
	image(t, "create", data, "64")
	image(t, "mkdir", data, "testdata")
	image(t, "mkdir", data, "testdata/issue37161")
	for _, name := range []string{"a", "b", "c"} {
		file := "testdata/issue37161/" + name
		image(t, "put", data, filepath.Join(os.Getenv("TEST_GOROOT"), "src/os", file), file)
	}
	applets := os.Getenv("TEST_APPLETS")
	if applets != "" {
		image(t, "--native", "mkdir", data, "bin")
		image(t, "--native", "put", data, applets, "bin/cat")
	}
	image(t, "import", path, "fixtures", data)
	var tests []suite
	imported := make(map[string]bool)
	for _, group := range []struct{ name, binary, cases string }{
		{"files", "os", "Append|AppendDoesntOverwrite|ChdirAndGetwd|Chmod|Chtimes|ChtimesDir|ChtimesOmit|ChtimesToUnixZero|CreateTemp|MkdirAll|MkdirAllAbsPath|MkdirAllWithSymlink|MkdirTemp|MkdirTempBadDir|MkdirTempBadPattern|OpenFileCreateExclDanglingSymlink|OpenFileDevNull|OpenFileKeepsPermissions|DevNullFile|Fstat"},
		{"paths", "os", "Executable|ReaddirSmallSeek|ReaddirOfFile|ReaddirnamesOneAtATime|Rename|RenameCaseDifference|SameFile|Seek|Symlink|Truncate|WriteFile"},
		{"root-open", "os", "RootOpen_File|RootOpen_Directory|RootOpenRoot|RootCreate|RootChmod|RootChtimes"},
		{"root-dirs", "os", "RootMkdir|RootMkdirAll|RootRemoveFile|RootRemoveDirectory|RootRemoveAll"},
		{"root-paths", "os", "RootStat|RootLstat|RootReadlink|RootRenameFrom|RootRenameTo|RootSymlink"},
		{"pipes", "os", "PipeEOF|PipeCloseRace|PipeIOCloseRace|PipeThreads|ReadTimeout|ReadTimeoutFluctuation|WriteTimeout"},
		{"subprocess", "exec", "Echo|Pipes|CatStdin|ExitCode|ExitStatus|DoubleStartLeavesPipesOpen|ExplicitPWD|ImplicitPWD|CommandRelativeName|ContextCancel|LookPathNotFound"},
		{"child-io", "exec", "NoExistExecutable|StdinClose|PipeLookPathLeak|IgnorePipeErrorOnSuccess|ClosePipeOnCopyError|OutputStderrCapture|DedupEnvEcho|EnvNULCharacter|Context|NoPath|Start_twice|Waitid|SIGCHLD"},
		{"signals", "signal", "Signal|Stop|Ignore|Ignored|NotifyContextNotifications|NotifyContextCancelParent|NotifyContextPrematureCancelParent|NotifyContextSimultaneousStop|Nohup|NotifyContextStop|Reset|SIGCONT"},
		{"syscalls", "syscall", "Dirent|DirentRepeat|Faccessat|Fchmodat|Gettimeofday|SeekFailure|PrlimitSelf|PrlimitFileLimit|Exec|ForkExecNilArgv"},
		{"sockets", "net", "AcceptTimeout|TCPServer|TCPListenAfterClose|TCPListenerName|ListenerClose|PacketConnClose"},
		{"udp", "net", "UDPServer|UDPReadTimeout|UDPConnLocalName|UDPZeroByteBuffer|UDPZeroBytePayload|UDPReadSizeError|WriteToUDP|UDPConnLocalAndRemoteNames"},
		{"socket-close", "net", "CloseRead|CloseWrite|ConnClose|ZeroByteRead|ReadTimeoutUnblocksRead|CloseUnblocksRead|CloseUnblocksReadUDP|NotTemporaryRead"},
		{"unix", "net", "UnixAndUnixpacketServer|UnixConnLocalAndRemoteNames|UnixUnlink|UnixAutobindClose|UnixAbstractLongNameNulStart"},
		{"unixgram", "net", "UnixgramServer|UnixgramAutobind|UnixgramLinuxAbstractLongName|ReadUnixgramWithUnnamedSocket|UnixgramZeroBytePayload|UnixgramZeroByteBuffer|UnixgramWrite|UnixgramConnLocalAndRemoteNames"},
		{"clocks", "time", "After|AfterFunc|AfterStop|AfterTick|AfterTimes|Ticker|Sleep|Reset|Sub|HasMonotonicClock|MonotonicAdd|MonotonicSub|MonotonicOverflow"},
		{"runtime", "runtime", "BadOpen|MmapErrorSign|PhysPageSize|YieldProgress|Preemption|PreemptionGC|PreemptionAfterSyscall|LockOSThreadNesting|GoroutineProfile|TimerFairness"},
	} {
		if !imported[group.binary] {
			imported[group.binary] = true
			image(t, "import-image", path, group.binary, filepath.Join(dir, group.binary+".test"))
		}
		args := "image=" + group.binary + " arg=-test.v arg=-test.timeout=90s"
		// The selected net tests dial local addresses. Short mode skips
		// even loopback connections to wildcard listeners.
		if group.binary != "net" {
			args += " arg=-test.short"
		}
		if group.name == "paths" {
			args += " files=fixtures"
		}
		if group.name == "syscalls" && applets != "" {
			args += " files=fixtures"
			group.cases += "|InvalidExec|ZeroSysProcAttr|Setpgid|Pgid"
		}
		if version.Compare(info.GoVersion, "go1.27") >= 0 {
			switch group.name {
			case "paths":
				group.cases += "|ReadDirFD"
			case "signals":
				group.cases += "|NotifyContextCause"
			case "udp":
				group.cases += "|ReadWriteMsgUDPAddrPortEmptyCmsg"
			case "unix":
				group.cases += "|UnixConnReadEOF"
			}
		}
		args += " arg=-test.run=^Test(" + group.cases + ")$"
		tests = append(tests, suite{name: group.name, config: args, success: "\nPASS\n", goCases: group.cases})
	}
	runSuites(t, path, tests)
}

func TestRustStdlib(t *testing.T) {
	artifacts := os.Getenv("TEST_RUST_STDLIB")
	if artifacts == "" {
		t.Skip("run make test-rust-stdlib")
	}
	// Cargo gives test executables hashed filenames. Its build messages
	// identify exactly which binaries came from this invocation.
	f, err := os.Open(artifacts)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	decoder := json.NewDecoder(f)
	binaries := make(map[string]string)
	for {
		var item struct {
			Target     struct{ Name string }
			Executable string
		}
		if err := decoder.Decode(&item); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if item.Executable != "" {
			binaries[item.Target.Name] = item.Executable
		}
	}
	path := filepath.Join(t.TempDir(), "rust.img")
	image(t, "create", path, "256")
	var tests []suite
	for _, name := range []string{"pipe", "barrier", "once", "mpsc", "dynamic_tests", "env", "env_modify", "create_dir_all_bare", "process_spawning"} {
		if binaries[name] == "" {
			t.Fatalf("missing Rust test binary %s", name)
		}
		image(t, "import-image", path, name, binaries[name])
		if name == "pipe" {
			tests = append(tests, suite{name: name, config: "image=pipe", success: "Test pipe_subprocess.rs success"})
		} else {
			tests = append(tests, suite{name: name, config: "image=" + name + " arg=--test-threads=1", success: "test result: ok."})
		}
	}
	runSuites(t, path, tests)
}

func TestBunUpstream(t *testing.T) {
	dir := os.Getenv("TEST_BUN_SRC")
	if dir == "" {
		t.Skip("run make test-bun-upstream with BUN_SRC and BUN_ELF")
	}
	path := filepath.Join(t.TempDir(), "bun.img")
	image(t, "create", path, "512")
	image(t, "import-image", path, "program", os.Getenv("TEST_BUN"))
	scripts := filepath.Join(t.TempDir(), "scripts.img")
	image(t, "create", scripts, "64")
	var tests []suite
	files := []string{
		"bun/http/listener-getsockname.test.ts",
		"bun/http/form-data-set-append.test.js",
		"bun/http/bun-serve-cookies.test.ts",
		"bun/http/serve-if-none-match.test.ts",
		"bun/net/localhost-loopback-contract.test.ts",
		"bun/util/readablestreamtoarraybuffer.test.ts",
		"node/fs/dir.test.ts",
		"node/fs/cp-symlink-target.test.ts",
		"node/http/numeric-header.test.ts",
		"node/http/node-http-status-after-write.test.ts",
		"node/stream/node-stream-uint8array.test.ts",
		"node/path/basename.test.js",
	}
	if applets := os.Getenv("TEST_APPLETS"); applets != "" {
		image(t, "--native", "mkdir", scripts, "bin")
		image(t, "--native", "put", scripts, applets, "bin/echo")
		files = append(files, "bun/spawn/spawnSync-many-without-a-turn-of-the-event-loop.test.ts")
	}
	for _, file := range files {
		name := filepath.Base(file)
		image(t, "--native", "put", scripts, filepath.Join(dir, "test/js", file), name)
		tests = append(tests, suite{name: name, config: "image=program files=scripts arg=test arg=--timeout=30000 arg=./" + name, success: " 0 fail"})
	}
	image(t, "import", path, "scripts", scripts)
	runSuites(t, path, tests)
}
