# Native applications

Capybara starts a program in user mode on the machine's CPU. It builds a Linux-style initial stack and handles the program's system calls itself. The program can be written in any language whose runtime fits this interface. A successful build only establishes that the toolchain could link the program. Test the paths your application actually uses.

Use trusted programs. The kernel, drivers and ABI are experimental. For software that needs a dynamic linker, a package manager or Linux services, use a [Roomette guest](machines.md). For scripts, you can import a compatible interpreter and pass it a file.

## Build the executable

| Capybara target | Go `GOARCH` | Rust target |
| --- | --- | --- |
| ARM64, including Raspberry Pi | `arm64` | `aarch64-unknown-linux-musl` |
| AMD64, including PC | `amd64` | `x86_64-unknown-linux-musl` |

### Go

In the directory of a Go `main` package, build a static Linux executable for the target CPU.

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -buildmode=exe -o /tmp/app.elf .
```

No custom Go toolchain or runtime patch is required. Disabling cgo selects the pure Go resolver and user lookup implementations in the standard library. A dependency with only a cgo implementation needs another build strategy. Even a pure Go binary can use an unsupported syscall, depend on a device or expect files that are absent. For timezone names, consider importing `time/tzdata`.

### Rust

For a standalone `main.rs` using the standard library, install the musl target and use the linker supplied by Rust.

```sh
rustup target add aarch64-unknown-linux-musl
rustc --target aarch64-unknown-linux-musl -C linker=rust-lld -O -o /tmp/app.elf main.rs
```

For a Cargo project with no external C dependencies, set the same options on target crates.

```sh
RUSTFLAGS="-C linker=rust-lld" cargo build --release --target aarch64-unknown-linux-musl
```

Import the executable from `target/aarch64-unknown-linux-musl/release/`. For x86-64 substitute `x86_64-unknown-linux-musl` throughout. The default static PIE from Rust 1.98.1 works on both CPUs. To produce a fixed-address executable, add [`-C relocation-model=static`](https://doc.rust-lang.org/rustc/codegen-options/index.html#relocation-model). The Rust integration test exercises threads, sockets and launching a Go helper over a Unix socket.

### BusyBox

`make test-busybox` downloads a checksum-verified static Alpine ARM64 or Debian AMD64 BusyBox and runs [a shell script](../test/native/busybox.sh). Set `BUSYBOX_ELF` to supply an existing executable instead. The default output is `build/busybox-native` on ARM64 or `build/amd64/busybox-native` on AMD64.

Import the executable as `program` using the [steps below](#install-and-run). Name the configuration `busybox.vm` so the first argument is the applet name.

```text
write busybox.vm guest=native image=program arg=uname arg=-m
start busybox
log busybox
```

### Python

[Astral's CPython 3.15.3 release](https://github.com/astral-sh/python-build-standalone/releases/tag/20261215) includes an unmodified static interpreter for each CPU. Choose the [`musl-lto+static-full` build](https://github.com/astral-sh/python-build-standalone/blob/main/docs/running.rst). The ordinary musl builds require a dynamic loader. The complete archive is about 83 MiB. The demo needs host Python 3, curl and a tar implementation with Zstandard support.

```sh
make ARCH=arm64 python-demo
make ARCH=arm64 run DISK=build/python-demo.img
```

For x86-64 use `make ARCH=amd64 python-demo` and `make ARCH=amd64 run DISK=build/amd64/python-demo.img`. Type `attach python` at the Capybara prompt. The [configuration](../test/native/python/python.vm) uses the basic interactive console. A message about the missing termcap database is harmless. Try this at `>>>`, then use `exit()` to return to Capybara.

```python
import sqlite3
db = sqlite3.connect("/example.db")
print(db.execute("select 6 * 7").fetchone())
db.close()
```

The [packaging script](../test/native/python/pack.py) verifies the download and keeps Python source files in `/install/lib/python315.zip` to conserve directory entries. `os.py` and the directory layout let even isolated child interpreters locate the library. Pure Python modules and extensions built into the interpreter, including SQLite and SSL, can work. This build cannot load third-party shared objects. The demo omits pip, ensurepip and site packages.

To run a script, put it on a copy of the prepared application disk. This example runs the [integration script](../test/native/python/check.py) on a fresh disk. Use the matching build directory for AMD64.

```sh
cp build/cpython/library.img library.img
go run ./cmd/disk --native put library.img test/native/python/check.py check.py
go run ./cmd/disk create scripts.img 256
go run ./cmd/disk import-image scripts.img program build/cpython/python.elf
go run ./cmd/disk import scripts.img library library.img
make ARCH=arm64 run DISK=scripts.img
```

```text
write python.vm guest=native image=program files=library cpus=2 memory=512 env=PYTHONHOME=/install arg=-B arg=/check.py
start python
log python
```

### DuckDB

The [DuckDB 2.0.1 release](https://github.com/duckdb/duckdb/releases/tag/v2.0.1) includes static libraries for both CPUs. Its prebuilt musl CLI still needs a loader, `libgcc_s` and `libstdc++`. The [Docker build](../test/native/duckdb/Dockerfile) links the matching shell entry point with the published archives. DuckDB's own registration script includes core functions, Parquet, JSON, ICU, autocomplete, TPC-H and TPC-DS.

```sh
docker buildx build --platform linux/arm64 --output type=local,dest=build/duckdb test/native/duckdb
make ARCH=arm64 test-duckdb
make ARCH=arm64 duckdb-demo
make ARCH=arm64 run DISK=build/duckdb-demo.img
```

For x86-64 use `linux/amd64`, `ARCH=amd64` and `DISK=build/amd64/duckdb-demo.img`. Type `attach duckdb` at the Capybara prompt and try these commands.

```sql
SET memory_limit='128MB';
CREATE OR REPLACE TABLE items AS SELECT i AS id FROM range(100000) AS r(i);
SELECT count(*), sum(id) FROM items;
CHECKPOINT;
```

The query returns 100,000 and 4,999,950,000. Use `.quit` to close `/data.db`, then `start duckdb` and `attach duckdb` to reopen it. The [demo](../test/native/duckdb/duckdb.vm) has a 128 MiB private disk and a 512 MiB process budget. The CLI test also checks transaction rollback, a CSV join and Parquet data after a full reboot. Use built-in extensions. Downloading and loading native extensions requires facilities outside this setup.

Both demo targets preserve existing disks. Set `PYTHON_DISK` or `DUCKDB_DISK` to a fresh path to create another disk. Keep important data outside `build/`, which `make clean` removes.

### Bun

The [official Linux musl archives](https://bun.com/docs/installation) tested here for Bun 1.5.0 still require a musl loader and `libstdc++.so.6`. For a direct test, the optional [Docker build](../test/native/bun/Dockerfile) uses the [1.5.0 sources](https://github.com/oven-sh/bun/tree/bun-v1.5.0). It downloads a compiler toolchain and dependencies and can take several GiB of memory and disk space. The normal Capybara build does not need Docker or Bun.

```sh
docker buildx build --platform linux/arm64 --output type=local,dest=build/bun test/native/bun
make ARCH=arm64 test-bun BUN_ELF=build/bun/bun-arm64-static
```

Substitute `amd64` for both occurrences of `arm64` in the test command and use `linux/amd64` for the build platform to target x86-64. A cross-build needs Docker support for running the target Alpine image. Use `--build-arg JOBS=1` to reduce peak memory use.

The [patch](../test/native/bun/static.patch) links musl and the C++ runtime statically, places the image at `0x10000000`, selects direct libc signal calls instead of looking them up through a dynamic linker, and limits compiler memory use. Bun's release checks warn about the changed library list and static initializers. This is a custom test build. The tests cover version output, JavaScript, asynchronous files and timers, HTTP on loopback, synchronous and asynchronous child processes, and loading a saved TypeScript file at the next start. They do not establish compatibility with native add-ons, package installation or every Bun API.

To try JavaScript interactively, follow the import steps below with `build/bun/bun-arm64-static` as the program. Use a 512 MiB disk for this larger image. At the prompt, run the following commands.

```text
write bun.vm guest=native image=program cpus=2 memory=512 arg=-e arg=console.log('bun-ok',6*7)
start bun
log bun
```

#### Serve a TypeScript file

The [example](../test/native/bun/server.ts) returns a greeting for GET and echoes the body of a POST. The commands below prepare a new disk, with the executable in one volume and the TypeScript file in another. Use fresh filenames. This is also how you can supply your own script without putting it into a command line.

```sh
go run ./cmd/disk create scripts.img 64
go run ./cmd/disk put scripts.img test/native/bun/server.ts server.ts
go run ./cmd/disk create demo.img 512
go run ./cmd/disk import-image demo.img program build/bun/bun-arm64-static
go run ./cmd/disk import demo.img scripts scripts.img
go run ./cmd/disk put demo.img test/native/bun/bun.vm bun.vm
make run ARCH=arm64 DISK=demo.img FORWARD=8080
```

For additional files, create their parent directories before importing `scripts.img`. For example, use `go run ./cmd/disk --native mkdir scripts.img lib` and `go run ./cmd/disk --native put scripts.img helper.ts lib/helper.ts`. The `--native` flag enables longer names, spaces and non-ASCII characters on private application disks. For `put` it preserves the source file's permission bits and modification time. Keep it off when editing the shell's disk.

The [configuration](../test/native/bun/bun.vm) starts the server at boot. In a second host terminal, try `curl http://127.0.0.1:8080/`. In the Capybara shell, `log bun` shows the port. Use `attach bun` and Ctrl-C for a graceful shutdown.

### Check the ELF

`file /tmp/app.elf` and, where available, `readelf -h -l -d /tmp/app.elf` show the CPU, type, segments and dependencies. The [loader](../internal/vm/elf.go) accepts little-endian ELF64 for the selected CPU in two forms.

- A fixed-address static executable (`ET_EXEC`) without a dynamic segment.
- A self-relocating static PIE (`ET_DYN`) with mapped program headers and a mapped, terminated `PT_DYNAMIC` table marked `DF_1_PIE`. The program performs its own relocations. Capybara adds a fixed load bias of `0x10000000`. There is no address randomization.

Neither form may request an interpreter (`PT_INTERP`) or require shared libraries. Up to eight `PT_LOAD` segments can occupy the ranges from `0x10000` to `0x08000000` or `0x10000000` to `0x40000000`, with upper bounds exclusive. Load pages cannot overlap, and a segment cannot be both writable and executable. The virtual address and file offset must match within a 4 KiB page and respect the advertised alignment. The entry point must lie in file-backed executable code.

## Install and run

With the VM off, run these commands in the Capybara checkout. Use a fresh path for the example disk. To add an application to an existing disk, skip `create` and choose a new image name.

```sh
go run ./cmd/disk create apps.img 256
go run ./cmd/disk import-image apps.img program /tmp/app.elf
make run ARCH=arm64 DISK=apps.img
```

At `capybara>`, create a configuration. `program` names the imported executable and `app` names this instance. Its initial `argv[0]` and `/proc/self/exe` target are `/bin/app`.

```text
write app.vm guest=native image=program
start app
log app
```

Use `ps` and `attach app` for a long-running program. Ctrl-C sends `SIGINT` to the native process group. Ctrl-T detaches and Ctrl-] stops the process. The log retains the last 16 KiB. The shell's process slot and the Linux PID returned by `getpid` are separate numbers.

To pass arguments and keep files across starts, create a dedicated empty volume once. Use an application that accepts the flags in the example.

```text
volume create home 96
write app.vm guest=native image=program files=home cpus=2 arg=--port=8080 env=MODE=test forward=8080:8080
start app
```

- Each `arg=WORD` contributes one argument. Each `env=NAME=value` sets one variable. The limit is 32 of each and 1024 bytes for the configuration. Words contain printable ASCII without spaces. There is no shell expansion or quoting. Values can contain `=`. Environment names use letters, digits and underscores and may not start with a digit.
- The default environment sets `HOME=/`, `PATH=/bin`, `GOMAXPROCS` to the assigned CPU count and `GODEBUG=containermaxprocs=0,updatemaxprocs=0`. Explicit settings override those defaults. The kernel supplies `CAPYBARA_VM` with the configuration text and `CAPYBARA_NETWORK` with the link setting. Keep secrets out of configuration files.
- For access from the QEMU host, also start QEMU with `make run ARCH=arm64 DISK=apps.img FORWARD=8080`. Listen on `0.0.0.0:8080`. A native service on the shared address listens on the first port in `forward=HOST:GUEST`. Use the same number on both sides. Roomette handles any translation to an inner Linux guest.
- Without `files=` each launch gets a private sparse 64 MiB RAM filesystem. `files=home` mounts a volume on the main disk exclusively for this process family. It can hold 8 to 4096 MiB. Capybara formats a completely unallocated volume on first use and refuses occupied volumes with an unrecognized format. Raw `disk=` attachments use a separate interface and cannot double as `files=`.

**Keep a backup of existing application volumes before upgrading.** Private mounts read the original WFS2 layout and write extended records for new files and directories. Earlier kernels cannot read these records. A heavily fragmented older file can require rewriting before it can store a longer name or independent timestamps. The main disk's shell files and volume names keep their original format.

To inspect a private volume, stop the machine and export the volume to a fresh file. For example, run these commands for the `home` volume above.

```sh
go run ./cmd/disk export apps.img home home.img
go run ./cmd/disk --native check home.img
go run ./cmd/disk --native ls home.img
```

## Linux ABI coverage

The [Go](../test/native/main.go), [Rust](../test/native/main.rs), [BusyBox and Bun](../test/native_test.go), [Python](../test/python_test.go) and [DuckDB](../test/duckdb_test.go) checks use ordinary Linux executables under QEMU. The table summarizes the paths and limits relevant to those runtimes.

| Area | Implemented paths and limits |
| --- | --- |
| Startup and threads | 16-byte-aligned initial stack, arguments, environment, program headers, page size, hardware capabilities, random bytes, entry point, executable name and vDSO in the auxiliary vector. Linux clone with TLS, thread ID stores and clear-on-exit futex wake, `set_tid_address`, AMD64 `ARCH_SET_FS`, scheduling affinity query and yield, `sysinfo`, resource usage and file descriptor limits. Up to 128 threads per process. |
| Memory | Demand-paged anonymous mappings, `mprotect`, `munmap`, selected `madvise` operations, `brk` and `mincore`. Up to 32 private file mapping ranges. File mappings use snapshots with zero-filled final pages. Within one ELF load segment, `mprotect` can reduce permissions or restore the original ones. Shared file writeback is unavailable. The initial stack is 8 MiB. |
| Time and synchronization | Monotonic and real time, process and thread CPU clocks, sleep and absolute deadlines, futex wait/wake and bitsets, interval timers and thread-directed profiling signals. CPU accounting and timer delivery have scheduler granularity. |
| Signals | Linux signal actions, thread masks, pending signals, timed waits, suspend, alternate stacks, `kill`, `tkill` and `tgkill` within the application. Return frames live on the user stack, so a handler can leave with `siglongjmp`. Includes asynchronous Go preemption, fault-to-panic handling, stop/continue, `SIGPIPE` and `SIGCHLD`. Repeated pending instances of a signal coalesce, including real-time signals. |
| Subprocesses | Private memory snapshots on fork, inherited open descriptions, `execve` of a compatible ELF, close-on-exec, `close_range` with flags 0 or `CLOSE_RANGE_CLOEXEC`, process groups, sessions, `waitid` and `wait4`. The Go vfork-style clone suspends the caller until exec or exit and uses a private snapshot. Parent-death notification tracks the parent process. No namespaces or pidfds. Fork requires an available process slot and memory for the copy. Raw volumes and active shadow mappings preclude fork and exec. |
| Files | Private WFS2 hierarchy, paths relative to directory descriptors, reads and writes at offsets, truncation, append, directory iteration, rename, unlink of open files and empty directories, symlinks, chmod, `utimensat`, `statfs` and `fstatfs`. Up to 127 bytes per component, 16 directory levels and 4096 metadata slots. Access, modification and change times are distinct. Reads leave the access time alone. One root identity, no multi-user permission model or hard links. |
| Special files | The executable, `/proc/self/auxv`, descriptor links under `/proc/self/fd` and `/dev/fd`, null, zero, random devices, root user/group entries, hostname, hosts and resolver settings. Network builds can expose the public root bundle at `/etc/ssl/certs/ca-certificates.crt`. The shell's files are outside the application's directory tree. |
| File locks | Advisory `fcntl` byte-range locks owned by a process or open file description and independent whole-file `flock` locks. A process family can hold 256 ranges. Blocking waits support signals. There is no lock deadlock detection. |
| Descriptors and polling | 512 ordinary descriptors per process, 512 open descriptions per family shared after dup or fork, pipes with 4096-byte buffers, eventfd with semaphore support, select, pselect6, poll, ppoll and up to 32 independent epoll sets per family. Both edge-triggered and one-shot registrations are supported. Signal-driven I/O with `O_ASYNC` is unavailable. |
| Networking | IPv4 TCP and UDP, blocking and nonblocking I/O, timeouts, vector I/O, message send/receive, peek and truncation flags, half-close, keepalive and abortive TCP close with zero linger. `127.0.0.1` stays within the application family even in a `NETWORK=off` build. No IPv6, IP fragment reassembly, arbitrary socket options or timed blocking close. |
| Local sockets | [Unix domain](https://man7.org/linux/man-pages/man7/unix.7.html) streams, datagrams and sequenced packets, including socket pairs, filesystem names, Linux abstract names and automatic binding. A socket path remains until unlinked. Abstract names last for the binding and are local to the process family. No ancillary data or descriptor passing. |

The kernel shares 12 process slots across all applications, children, utilities and guests. A process family shares its memory accounting, private files and network scope. Resource exhaustion can cause an otherwise supported operation to fail.

## Checking a Go release

The runtime audit covers Go 1.26.0 and 1.27.5. The important sources are under `$(go env GOROOT)/src`.

- `runtime/sys_linux_{arm64,amd64}.s`, `runtime/os_linux.go` and `runtime/defs_linux_*.go` for raw calls, TLS, auxiliary data, clocks, affinity and signal structures.
- `runtime/signal_unix.go`, `runtime/signal_linux_*.go` and `runtime/netpoll_epoll.go` for signal context changes, asynchronous preemption, profiling and the epoll wakeup path.
- `syscall/exec_linux.go`, `os/pidfd_linux.go`, `os/wait_waitid.go` and `os/root_unix.go` for child setup, wait fallbacks and directory-relative file access. Unsupported probes such as `pidfd_open` and `clone3` return `ENOSYS`. A normal `os/exec.Command` can use clone, a close-on-exec error pipe and the PID-based wait path.

Check the [common dispatcher](../kernel/syscall.go) and [AMD64 number translation](../kernel/process_amd64.go) together. Matching a syscall number is only the first step. Argument registers, flag values, errno results, structure layout and blocking behavior all affect compatibility.

```sh
make test-native
make ARCH=amd64 test-native
make NETWORK=off test-native
make NATIVE_GO='GOTOOLCHAIN=go1.26.0 go' test-native
make test-rust
make ARCH=amd64 test-rust
```

The native tests import programs into disposable disks. They do not require a Roomette checkout. `NATIVE_GO` chooses the compiler for the test program and leaves the kernel toolchain alone.

## Upstream tests

The [integration runner](../test/upstream_test.go) runs selected tests from each project inside Capybara. It checks the reported results and exit code, and verifies that the machine gets its free memory back after every group. These are targeted compatibility checks. They do not run the entire upstream suites. Use `ARCH=amd64` to change CPU or `NETWORK=off` to exercise only the local stack.

Run `make test-busybox` first and pass `BUSYBOX_ELF=build/busybox-native` to the Go and Bun targets to add four Go process-group and exec tests using `/bin/cat` and a Bun test spawning `/bin/echo` 60 times. On AMD64 use `build/amd64/busybox-native`.

### Go standard library

```sh
make test-go-stdlib
make ARCH=amd64 NATIVE_GO='GOTOOLCHAIN=go1.26.0 go' test-go-stdlib
```

The target cross-compiles the toolchain's `os`, `os/exec`, `os/signal`, `syscall`, `net`, `time` and `runtime` tests with `go test -c`. It includes timezone data and imports the directory fixture for `TestReaddirSmallSeek`. Most groups use short mode. The selected network cases use local peers and enable wildcard listeners. The runner reports top-level tests, so an IPv6 or external-tool subtest can still skip inside a passing test. Four selected tests first appear in Go 1.27.

### Rust standard library

```sh
rustup component add rust-src
rustup target add aarch64-unknown-linux-musl
make test-rust-stdlib
```

Use the same toolchain for Cargo, `rustc`, `rust-src` and the musl target. The target copies unmodified tests from `library/std/tests` to the build directory. Cargo fetches the [pinned test dependencies](../test/native/rust-stdlib/Cargo.lock) on first use. The selection covers pipes, process spawning, directory creation, the environment, thread-local storage, barriers, once and channels in Rust 1.98.1. The multithreaded environment test is marked for Miri only. Set `RUST_TESTS` to the source directory if it is installed separately.

### CPython standard library

```sh
make test-python
make test-python-stdlib
```

The first target tests the REPL and runs a script twice to check process locks, asyncio, signals and persistent SQLite data. The second runs selected CPython 3.15.3 modules with `python -m unittest`. They cover polling, forks and threads, socket servers, signals, file locking, temporary files, SQLite, JSON and compression. The runner installs BusyBox as `/bin/sh` and `/bin/sleep` for the poll tests. The counts include upstream skips, such as unavailable selector backends and tests that require a non-root user.

### DuckDB SQL logic tests

Use the [optional build](../test/native/duckdb/Dockerfile) with its test stage and the matching source checkout.

```sh
docker buildx build --platform linux/arm64 --target test-runner \
  --output type=local,dest=build/duckdb test/native/duckdb
src=$(mktemp -d)
git clone --depth 1 --branch v2.0.1 https://github.com/duckdb/duckdb.git "$src"
make test-duckdb-upstream DUCKDB_SRC="$src"
```

The [test](../test/duckdb_test.go) copies 27 unmodified `.test` files to a private disk. DuckDB's [SQL logic test runner](https://duckdb.org/docs/current/dev/sqllogictest/overview) discovers them and verifies the results. Cases include transactions, storage restarts, Unicode filenames, indexing, constraints, joins, window functions and aggregates. The runner is separate from the CLI.

### Bun upstream tests

Use the matching source tree and the [static executable](#bun). These commands keep the source outside the Capybara checkout.

```sh
src=$(mktemp -d)
git clone --depth 1 --branch bun-v1.5.0 https://github.com/oven-sh/bun.git "$src"
make test-bun-upstream BUN_SRC="$src" BUN_ELF=build/bun/bun-arm64-static
```

This runs unmodified Bun and Node compatibility test files with `bun test`, including local HTTP servers, headers and cookies, form data, streams, directory iteration and symlinks. The tests use a private volume and need no external server.
