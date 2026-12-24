# Native applications

Capybara starts a program in user mode on the machine's CPU. It builds a Linux-style initial stack and handles the program's system calls itself. The program can be written in any language whose runtime fits this interface. A successful build only establishes that the toolchain could link the program. Test the paths your application actually uses.

Use trusted programs. The kernel, driver and ABI implementations are experimental. A dynamically linked distribution, shell scripts, package managers and applications that need Linux services generally belong inside a [Roomette guest](machines.md).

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
rustc --target aarch64-unknown-linux-musl -C linker=rust-lld \
  -C relocation-model=static -O -o /tmp/app.elf main.rs
```

For a Cargo project with no external C dependencies, set the same options on target crates.

```sh
RUSTFLAGS="-C linker=rust-lld -C relocation-model=static" \
  cargo build --release --target aarch64-unknown-linux-musl
```

Import the executable from `target/aarch64-unknown-linux-musl/release/`. For x86-64 substitute `x86_64-unknown-linux-musl` throughout. The [relocation model](https://doc.rust-lang.org/rustc/codegen-options/index.html#relocation-model) matters because a static PIE can still require relocation at startup.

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

The [configuration](../test/native/bun/bun.vm) starts the server at boot. In a second host terminal, try `curl http://127.0.0.1:8080/`. In the Capybara shell, `log bun` shows the port. Use `attach bun` and Ctrl-C for a graceful shutdown.

### Check the ELF

`file /tmp/app.elf` and, where available, `readelf -h -l /tmp/app.elf` show the CPU, type and segments. The [loader](../internal/vm/elf.go) accepts little-endian ELF64 `ET_EXEC` for the selected CPU. It rejects `PT_INTERP`, `PT_DYNAMIC`, overlapping load pages and writable executable load segments. Up to eight `PT_LOAD` segments can occupy the ranges from `0x10000` to `0x08000000` or `0x10000000` to `0x40000000`, with upper bounds exclusive. The virtual address and file offset must have the same offset within a 4 KiB page. The entry point must lie in file-backed executable code.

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

## Local display and input

A native program can request the screen with `guest=native image=program display=on`. Start a graphical QEMU console with `make run-display DISK=apps.img`. The [DOOM port](doom.md) uses this interface unchanged on QEMU and on the Pi. The kernel selects a VirtIO GPU and input devices in the VM, or a firmware framebuffer and USB devices on a board.

The [Go client](../internal/display/client_linux.go) wraps Capybara syscall `0x4344`. Its arguments are the operation number and the two values in the table. Only the initial process of an authorized application can open the screen. While it owns the screen, physical input goes to the application. The serial line remains available for the shell.

| Operation | Arguments | Result |
| --- | --- | --- |
| 1 · Open | width, height | Exclusive access. Both dimensions must fit the screen and the frame must fit in one 2 MiB block charged to the process. |
| 2 · Present | pixel address, byte length | Submit exactly width × height tightly packed little-endian `0x00RRGGBB` pixels. The kernel centers an integer enlargement and converts to the device format. Retry or skip a frame on `EAGAIN`. |
| 3 · Read | event address, event capacity | Read up to 128 queued events without blocking. The return value is the number of events. |
| 4 · Close | 0, 0 | Release the screen and restore the text console. Exit and exec also release it. |
| 5 · Play | sample address, stereo frame count | Queue 1–512 pairs of signed 16-bit samples, left then right, at 11025 Hz. Returns `ENODEV` without an audio driver or `EAGAIN` when full. |

Each [event](../internal/display/display.go) is a 16-bit kind, a 16-bit code and a signed 32-bit value. Keys use physical USB HID usages. Mouse buttons use 0 for left, 1 for right and 2 for middle. Both report 1 on press and 0 on release. Relative motion uses axis 0 for X and 1 for Y. On `Reset`, release all held keys and buttons because events were lost. Ctrl-] stops an unresponsive owner.

A display driver supplies the [surface](../internal/display/surface.go) dimensions, stride, channel order and color depth. A driver that needs an explicit transfer also supplies a flush function. The native application sees the same pixels and events either way. Only kernel-owned memory is exposed to the devices.

## Linux ABI coverage

The primary checks are the guest programs [in Go](../test/native/main.go), [in Rust](../test/native/main.rs) and [the Bun tests](../test/native_test.go). They exercise the ABI from ordinary Linux executables under QEMU. The table summarizes the paths and limits relevant to those runtimes.

| Area | Implemented paths and limits |
| --- | --- |
| Startup and threads | 16-byte-aligned initial stack, arguments, environment, program headers, page size, hardware capabilities, random bytes, entry point, executable name and vDSO in the auxiliary vector. Linux clone with TLS, thread ID stores and clear-on-exit futex wake, `set_tid_address`, AMD64 `ARCH_SET_FS`, scheduling affinity query and yield, `sysinfo`, resource usage and file descriptor limits. Up to 32 threads per process. |
| Memory | Demand-paged anonymous mappings, `mprotect`, `munmap`, selected `madvise` operations, `brk` and `mincore`. Up to 32 private file mapping ranges. File mappings use snapshots with zero-filled final pages. Within one ELF load segment, `mprotect` can reduce permissions or restore the original ones. Shared file writeback is unavailable. The initial stack is 8 MiB. |
| Time and synchronization | Monotonic and real time, process and thread CPU clocks, sleep and absolute deadlines, futex wait/wake and bitsets, interval timers and thread-directed profiling signals. CPU accounting and timer delivery have scheduler granularity. |
| Signals | Linux signal actions, thread masks, pending signals, timed waits, suspend, alternate stacks, return frames, `kill`, `tkill` and `tgkill` within the application. Includes asynchronous Go preemption, fault-to-panic handling, stop/continue, `SIGPIPE` and `SIGCHLD`. Up to four nested handlers. Repeated pending instances of a signal coalesce, including real-time signals. |
| Subprocesses | Private memory snapshots on fork, inherited open descriptions, `execve` of a compatible ELF, close-on-exec, `close_range` with flags 0 or `CLOSE_RANGE_CLOEXEC`, process groups, sessions, `waitid` and `wait4`. The Go vfork-style clone suspends the caller until exec or exit and uses a private snapshot. Parent-death notification tracks the parent process. No namespaces or pidfds. Fork requires an available process slot and memory for the copy. Raw volumes and active shadow mappings preclude fork and exec. |
| Files | Private WFS2 hierarchy, paths relative to directory descriptors, reads and writes at offsets, truncation, append, directory iteration, rename, unlink of open files, symlinks, chmod, modification time, `statfs` and `fstatfs`. Up to 48 bytes per component, 16 directory levels and 4096 metadata slots. One root identity, no multi-user permission model or hard links. The single stored timestamp supplies atime, mtime and ctime. |
| Special files | The executable, `/proc/self/auxv`, descriptor links, null, zero, random devices, root user/group entries, hostname, hosts and resolver settings. Network builds can expose the public root bundle at `/etc/ssl/certs/ca-certificates.crt`. The shell's files are outside the application's directory tree. |
| Descriptors and polling | 200 ordinary descriptors per process, shared open descriptions after dup or fork, pipes with 4096-byte buffers, eventfd with semaphore support, poll, ppoll and up to 32 independent epoll sets per family. Both edge-triggered and one-shot registrations are supported. |
| Networking | IPv4 TCP and UDP, blocking and nonblocking I/O, timeouts, vector I/O, message send/receive, peek and truncation flags, half-close and keepalive. `127.0.0.1` stays within the application family even in a `NETWORK=off` build. Unnamed Unix stream pairs via `socketpair` support bidirectional local communication. No IPv6, named Unix sockets, arbitrary socket options or ancillary data. |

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
