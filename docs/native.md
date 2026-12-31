# Native applications

Capybara starts a program in user mode on the machine's CPU. It builds a Linux-style initial stack and handles the program's system calls itself. The program can be written in any language whose runtime fits this interface. A successful build only establishes that the toolchain could link the program. Test the paths your application actually uses.

Use trusted programs. The kernel, drivers and ABI are experimental. For software that needs a package manager or Linux services, use a [Roomette guest](machines.md). For scripts, you can import a compatible interpreter and pass it a file.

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

No custom Go toolchain or runtime patch is required. Disabling cgo selects the pure Go resolver and user lookup implementations in the standard library. Even a pure Go binary can use an unsupported syscall, depend on a device or expect files that are absent. For timezone names, consider importing `time/tzdata`.

If you use `-buildmode=pie`, check the ELF even with `CGO_ENABLED=0`. The Go linker can emit a `PT_INTERP` request with no direct library dependencies. In that case, install the [requested loader](#dynamic-linking) on the application's private volume.

For a project that needs cgo, use a C compiler, headers and libraries for the target Linux system. With the GNU ARM64 cross toolchain installed, build the program as follows.

```sh
CGO_ENABLED=1 GOOS=linux GOARCH=arm64 CC=aarch64-linux-gnu-gcc go build -trimpath -o /tmp/app.elf .
```

For x86-64 use `GOARCH=amd64 CC=x86_64-linux-gnu-gcc`. Check the resulting ELF and [install its loader and libraries](#dynamic-linking) from the same target environment.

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

Import the executable from `target/aarch64-unknown-linux-musl/release/`. For x86-64 substitute `x86_64-unknown-linux-musl` throughout. With Rust 1.98.1 the commands above produced a fixed-address executable on ARM64 and a static PIE on AMD64. Both ran successfully. To request a fixed-address executable, add [`-C relocation-model=static`](https://doc.rust-lang.org/rustc/codegen-options/index.html#relocation-model). The Rust integration test exercises threads, sockets and launching a Go helper over a Unix socket.

A GNU Linux Rust build can also run with [dynamic linking](#dynamic-linking). Run `make test-rust-dynamic` to compile the same program as a PIE with glibc. The [Docker build](../test/native/rust.Dockerfile) runs the compiler on the build CPU and supplies the target's Linux standard library, loader, `libc.so.6` and `libgcc_s.so.1`. The resulting program starts itself and a statically linked Go helper.

### BusyBox

`make test-busybox` downloads a checksum-verified static Alpine ARM64 or Debian AMD64 BusyBox and runs [a shell script](../test/native/busybox.sh). Set `BUSYBOX_ELF` to supply an existing executable instead. The default output is `build/busybox-native` on ARM64 or `build/amd64/busybox-native` on AMD64.

Import the executable as `program` using the [steps below](#install-and-run). Name the configuration `busybox.vm` so the first argument is the applet name.

```text
write busybox.vm guest=native image=program arg=uname arg=-m
start busybox
log busybox
```

### Python

For a Python prompt with native extension modules, including `import duckdb`, use the [dynamic Python demo](#use-duckdb-from-python). For a smaller library volume with built-in modules, choose the static build below.

[Astral's CPython 3.15.3 release](https://github.com/astral-sh/python-build-standalone/releases/tag/20261215) includes an unmodified static interpreter for each CPU. Choose the [`musl-lto+static-full` build](https://github.com/astral-sh/python-build-standalone/blob/main/docs/running.rst). The complete archive is about 83 MiB. The demo needs host Python 3, curl and a tar implementation with Zstandard support.

```sh
make ARCH=arm64 python-demo
make ARCH=arm64 run-base DISK=build/python-demo.img
```

For x86-64 use `make ARCH=amd64 python-demo` and `make ARCH=amd64 run-base DISK=build/amd64/python-demo.img`. Type `attach python` at the Capybara prompt. The [configuration](../test/native/python/python.vm) uses the basic interactive console. If the host has `tic`, the build installs a minimal terminal description for libedit. Without it, Python may warn about missing termcap data. Try this at `>>>`, then use `exit()` to return to Capybara.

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
make ARCH=arm64 run-base DISK=scripts.img
```

```text
write python.vm guest=native image=program files=library cpus=2 memory=512 env=PYTHONHOME=/install arg=-B arg=/check.py
start python
log python
```

### DuckDB

The published [DuckDB 2.0.1](https://github.com/duckdb/duckdb/releases/tag/v2.0.1) musl CLI runs directly. Docker Buildx verifies the archive checksum and packages the Alpine loader, `libgcc_s` and `libstdc++` alongside the database. The executable is unchanged.

```sh
make ARCH=arm64 test-duckdb-dynamic
make ARCH=arm64 duckdb-dynamic-demo
make ARCH=arm64 run-base DISK=build/duckdb-dynamic-demo.img
```

For x86-64 use `ARCH=amd64` and `DISK=build/amd64/duckdb-dynamic-demo.img`. The same [Dockerfile](../test/native/duckdb/Dockerfile) can also link a static CLI from the release's archives. This option includes core functions, Parquet, JSON, ICU, autocomplete, TPC-H and TPC-DS.

```sh
docker buildx build --platform linux/arm64 --output type=local,dest=build/duckdb test/native/duckdb
make ARCH=arm64 test-duckdb
make ARCH=arm64 duckdb-demo
make ARCH=arm64 run-base DISK=build/duckdb-demo.img
```

For the static x86-64 build use `linux/amd64`, `ARCH=amd64` and `DISK=build/amd64/duckdb-demo.img`. In either demo, type `attach duckdb` at the Capybara prompt and try these commands.

```sql
SET memory_limit='128MB';
CREATE OR REPLACE TABLE items AS SELECT i AS id FROM range(100000) AS r(i);
SELECT count(*), sum(id) FROM items;
CHECKPOINT;
```

The query returns 100,000 and 4,999,950,000. Use `.quit` to close `/data.db`, then `start duckdb` and `attach duckdb` to reopen it. The [demo](../test/native/duckdb/duckdb.vm) has a 128 MiB private disk and a 512 MiB process budget. Use built-in extensions. Downloading and loading native extensions requires facilities outside this setup.

The [CLI test](../test/duckdb_test.go) checks rollback and reads the database, CSV and Parquet files after a reboot. On the third boot it opens the interactive console, interrupts a running query with Ctrl-C, checks the next result, commits a new table and starts another transaction. The test terminates its own emulator with that transaction open, checks the filesystem and write-ahead log, then boots again to verify that only the committed data survived. This simulates an abrupt VM stop on a disposable disk. It does not test loss of power to a physical storage device.

Ctrl-C leaves the console usable. DuckDB 2.0.1 counts the interrupted statement as an error, so `.quit` can return status 1 even when the next query succeeded.

#### Use DuckDB from Python

The [dynamic demo](../test/native/python/dynamic.py) uses the GNU build of [CPython 3.15.3](https://github.com/astral-sh/python-build-standalone/releases/tag/20261215) and the [DuckDB 2.0.1 manylinux wheel](https://pypi.org/project/duckdb/2.0.1/). It checks both SHA-256 digests and uses the loader and runtime libraries from Debian trixie. The build needs Docker Buildx with support for the target CPU, host Python 3, curl and tar.

```sh
make ARCH=arm64 test-python-dynamic
make ARCH=arm64 python-dynamic-demo
make ARCH=arm64 run-base DISK=build/python-dynamic-demo.img
```

Use `ARCH=amd64` and `DISK=build/amd64/python-dynamic-demo.img` for x86-64. Enter `attach python` and try the following at `>>>`.

```python
import duckdb
print(duckdb.sql('select count(*), sum(i) from range(100000) r(i)').fetchall())
```

Expect `[(100000, 4999950000)]`. Python loads the wheel's native extension into the interpreter process. The private volume holds the shared objects and an uncompressed standard library zip so imports can start before the zlib extension loads. The demo omits Tk, pip and ensurepip. Use `exit()` to return to the shell. Both dynamic demos preserve existing disks when you rerun the build.

The static interpreter can call the CLI through `subprocess`. After building the [DuckDB executable](#duckdb), prepare a Python disk with the CLI installed at `/bin/duckdb`.

```sh
make ARCH=arm64 WITH_DUCKDB=1 python-demo
make ARCH=arm64 run-base DISK=build/python-duckdb-demo.img
```

Enter `attach python`, then try this at the Python prompt.

```python
import query
query.example()
```

The [example](../test/native/python/query.py) sends SQL through stdin and parses JSON from stdout. It creates a table from a CSV file, writes Parquet and opens the database in a second process to join the table to that file. Expect `DuckDB verified 4096 rows, sum 8386560`. It uses a temporary directory and removes the sample data when done.

Run `make ARCH=arm64 WITH_DUCKDB=1 test-python` to check the example and the other Python tests on a disposable disk. For x86-64 use `ARCH=amd64` and `build/amd64/python-duckdb-demo.img`.

### Bun

The [official Linux musl builds](https://bun.com/docs/installation) tested for Bun 1.5.0 (ARM64 and x64 baseline) extend into Capybara's reserved device range at `0x08000000`. The loader rejects those addresses even with the matching libraries installed. For a direct test, the optional [Docker build](../test/native/bun/Dockerfile) uses the [1.5.0 sources](https://github.com/oven-sh/bun/tree/bun-v1.5.0). It downloads a compiler toolchain and dependencies and can take several GiB of memory and disk space. The normal Capybara build does not need Docker or Bun.

```sh
docker buildx build --platform linux/arm64 --output type=local,dest=build/bun test/native/bun
make ARCH=arm64 test-bun
```

For x86-64 use `ARCH=amd64` and the `linux/amd64` build platform. A cross-build needs Docker support for running the target Alpine image. Use `--build-arg JOBS=1` to reduce peak memory use. The test and demo look for `build/bun/bun-ARCH-static` by default. Set `BUN_ELF` to use a different path.

The [patch](../test/native/bun/static.patch) links musl and the C++ runtime statically, places the image at `0x10000000`, selects direct libc signal calls instead of looking them up through a dynamic linker, and limits compiler memory use. Bun's release checks warn about the changed library list and static initializers. This is a custom test build. The tests cover version output, JavaScript, asynchronous files and timers, HTTP on loopback, synchronous and asynchronous child processes, and loading a saved TypeScript file at the next start. They do not establish compatibility with native add-ons, package installation or every Bun API.

To try JavaScript interactively, follow the import steps below with `build/bun/bun-arm64-static` as the program. Use a 512 MiB disk for this larger image. At the prompt, run the following commands.

```text
write bun.vm guest=native image=program cpus=2 memory=512 arg=-e arg=console.log('bun-ok',6*7)
start bun
log bun
```

#### Serve a TypeScript file

The [example](../test/native/bun/server.ts) returns a greeting for GET and echoes the body of a POST. After building Bun, run these commands.

```sh
make ARCH=arm64 bun-demo
make ARCH=arm64 run-base DISK=build/bun-demo.img FORWARD=8080
```

The [configuration](../test/native/bun/bun.vm) starts the server at boot. In a second host terminal, try `curl http://127.0.0.1:8080/`. In the Capybara shell, `log bun` shows the port. Use `attach bun` and Ctrl-C for a graceful shutdown.

All three demo targets preserve existing disks. The combined Python and DuckDB demo uses a separate disk. Set `PYTHON_DISK`, `DUCKDB_DISK` or `BUN_DISK` to a fresh path to create another disk. Keep important data outside `build/`, which `make clean` removes.

To supply your own script, create the disk manually. These commands place the executable and the TypeScript file in separate volumes. Use fresh filenames.

```sh
go run ./cmd/disk create scripts.img 64
go run ./cmd/disk put scripts.img test/native/bun/server.ts server.ts
go run ./cmd/disk create demo.img 512
go run ./cmd/disk import-image demo.img program build/bun/bun-arm64-static
go run ./cmd/disk import demo.img scripts scripts.img
go run ./cmd/disk put demo.img test/native/bun/bun.vm bun.vm
make run-base ARCH=arm64 DISK=demo.img FORWARD=8080
```

For additional files, create their parent directories before importing `scripts.img`. For example, use `go run ./cmd/disk --native mkdir scripts.img lib` and `go run ./cmd/disk --native put scripts.img helper.ts lib/helper.ts`. The `--native` flag enables longer names, spaces and non-ASCII characters on private application disks. For `put` it preserves the source file's permission bits and modification time. Keep it off when editing the shell's disk.

### Check the ELF

Run the [kernel's ELF checks](../internal/vm/elf.go) on the host before importing an executable.

```sh
go run ./cmd/disk check-image /tmp/app.elf arm64
```

Use `amd64` for x86-64 or omit the last argument to detect the architecture. The command reads the file without executing it or touching a disk image. It reports the executable type, file size and main entry address, or a reason for rejection. It also prints the interpreter path and, when section headers are available, direct library dependencies. A successful check cannot establish which Linux system calls, CPU features or files the program needs at runtime.

`file /tmp/app.elf` and, where available, `readelf -h -l -d /tmp/app.elf` give more detail. The loader accepts little-endian ELF64 for the selected CPU in three forms.

- A fixed-address static executable (`ET_EXEC`) without a dynamic segment.
- A self-relocating static PIE (`ET_DYN`) with mapped program headers and a mapped, terminated `PT_DYNAMIC` table marked `DF_1_PIE`. The program performs its own relocations. Both static and dynamic PIEs use a fixed load bias of `0x10000000`. There is no address randomization.
- A dynamically linked executable (`ET_EXEC`) or PIE (`ET_DYN`) with mapped program headers, a mapped `PT_DYNAMIC` table and one absolute `PT_INTERP` path. The interpreter must be an executable, self-relocating `ET_DYN` for the same CPU, with no interpreter or library dependencies of its own.

The main program and interpreter can each have up to eight `PT_LOAD` segments in the ranges from `0x10000` to `0x08000000` or `0x10000000` to `0x40000000`, with upper bounds exclusive. Dynamically linked programs reserve `0x38000000` to `0x40000000` for the interpreter. Load pages cannot overlap, and a segment cannot be both writable and executable. The virtual address and file offset must match within a 4 KiB page and respect the advertised alignment. The entry point must lie in file-backed executable code.

The volume loader can index an image of up to 1 GiB. It also needs a contiguous run of physical memory for that file. For `execve` and for the ELF interpreter, each executable read from the application's private filesystem can be up to 288 MiB. Snapshots count toward the application memory budget.

### Dynamic linking

The kernel resolves the `PT_INTERP` path inside the native application's `files=` volume. It maps the main program and the interpreter, then enters the interpreter with the main program's `AT_ENTRY` and `AT_PHDR` and the loader's `AT_BASE`. The [user-space linker](https://man7.org/linux/man-pages/man8/ld.so.8.html) locates shared libraries, relocates symbols, initializes TLS and handles `dlopen`.

Stage the matching executable loader at its requested path and include the libraries and their dependencies. Keep the architecture, libc and symbol versions consistent. Preserve executable bits and symlinks. The disk tool copies link targets literally, so absolute links resolve inside the guest. It only checks a loader file when you give its host path explicitly. `check-image` cannot establish whether the volume contains every dependency.

The [integration example](../test/native/dynamic) builds a C PIE, a fixed-address child, a plugin and a cgo program. It checks callbacks, thread-local storage, `dlopen` and failed `execve` calls. The targets also run the native Go tests twice as a pure Go PIE linked with `-ldflags="-I /lib/loader.so"`. Only the selected loader is installed on that test volume.

The Make targets use Docker Buildx for the selected CPU. Supply `DYNAMIC_DIR` with the same layout to run prebuilt C and cgo examples without Docker.

```sh
make ARCH=arm64 test-dynamic
make ARCH=arm64 LIBC=glibc test-dynamic
```

The following example installs the musl cgo program. For your own application, substitute its executable and staging tree, and use a fresh disk name. The loader in the example is the regular file behind a guest symlink.

```sh
d=build/dynamic-musl
go run ./cmd/disk check-image "$d/go" arm64 "$d/root/lib/loader.so"
go run ./cmd/disk --native create libs.img 64 "$d/root"
go run ./cmd/disk create linked.img 128
go run ./cmd/disk import-image linked.img program "$d/go"
go run ./cmd/disk import linked.img home libs.img
make ARCH=arm64 run-base DISK=linked.img
```

At the Capybara prompt, start the program with the private volume attached.

```text
write linked.vm guest=native image=program files=home cpus=2 memory=256 env=LD_LIBRARY_PATH=/lib
start linked
log linked
```

Expect `cgo ok`. A missing interpreter prevents startup. Missing libraries produce diagnostics from the loader in the program log. Library files use private mappings. Related processes can share read-only pages from a file snapshot. Granting write access makes subsequent changes private. Unrelated applications have separate backing storage.

## Install and run

With the VM off, run these commands in the Capybara checkout. Use a fresh path for the example disk. To add an application to an existing disk, skip `create` and choose a new image name.

```sh
go run ./cmd/disk create apps.img 256
go run ./cmd/disk import-image apps.img program /tmp/app.elf
make run-base ARCH=arm64 DISK=apps.img
```

At `capybara:/>`, create a configuration. `program` names the imported executable and `app` names this instance. Its initial `argv[0]` and `/proc/self/exe` target are `/bin/app`.

```text
write app.vm guest=native image=program
start app
log app
```

Use `ps` and `attach app` for a long-running program. By default Ctrl-C sends `SIGINT` to the terminal's foreground process group and Ctrl-D ends input on an empty line. Programs can change these keys and the input mode with `termios`. Ctrl-T detaches and Ctrl-] stops the process. The log retains the last 16 KiB. The shell's process slot and the Linux PID returned by `getpid` are separate numbers.

To boot directly into an interactive app, save `console=on`. The following example uses the imported executable above. Stop any running copy before restarting the machine.

```text
write app.vm guest=native image=program console=on restart=always
reboot
```

The first eligible [guest configuration](machines.md#describe-a-guest) starts after password setup, ahead of Zsh or the Capybara prompt. The app gets the full local display and keyboard. Ctrl-T returns to the management prompt and `attach app` reconnects. Ctrl-] stops the app, including during a restart delay. Edit the file to remove `console=on` before the next boot to keep the shell.

Omit `restart` for a one-shot app or use `restart=on` to retry only after errors. Use `autostart=on` alone for a background service. Manual `start app` always starts in the background.

Native apps with `console=on` get `TERM=capybara` and `TERMINFO=/etc/terminfo` by default. The read-only terminal entry describes 256 colors, cursor controls and the alternate screen. Set `env=TERM=dumb` for plain output, or supply your own `env=TERM=...` and `env=TERMINFO=...` for an app with its own terminal database.

To pass arguments and keep files across starts, create a dedicated empty volume once. Use an application that accepts the flags in the example.

```text
volume create home 96
write app.vm guest=native image=program files=home cpus=2 arg=--port=8080 env=MODE=test forward=8080:8080
start app
```

- Each `arg=WORD` contributes one argument. Each `env=NAME=value` sets one variable. The limit is 32 of each and 1024 bytes for the configuration. Words contain printable ASCII without spaces. There is no shell expansion or quoting. Values can contain `=`. Environment names use letters, digits and underscores and may not start with a digit.
- The default environment sets `HOME=/`, `PATH=/bin`, `GOMAXPROCS` to the assigned CPU count and `GODEBUG=containermaxprocs=0,updatemaxprocs=0`. Explicit settings override those defaults. The kernel supplies `CAPYBARA_VM` with the configuration text and `CAPYBARA_NETWORK` with the link setting. Keep secrets out of configuration files.
- For access from the QEMU host, also start QEMU with `make run-base ARCH=arm64 DISK=apps.img FORWARD=8080`. Listen on `0.0.0.0:8080`. A native service on the shared address listens on the first port in `forward=HOST:GUEST`. Use the same number on both sides. Roomette handles any translation to an inner Linux guest.
- Without `files=` each launch gets a private sparse 64 MiB RAM filesystem. `files=home` mounts a volume on the main disk exclusively for this process family. Its size can be 8 MiB to 256 GiB. It holds up to 4,096 files and directories, including the system directories. Capybara formats a completely unallocated volume on first use and refuses occupied volumes with an unrecognized format. Raw `disk=` attachments use a separate interface and cannot double as `files=`.
- On the main VirtIO disk, a private volume may reuse [clean file pages](kernel.md) across successive launches. The kernel checks the mount and disk revision each time. A disk write or reset between launches prevents reuse. The system can take the memory back immediately. You can use this read cache with either writeback setting.

For a larger disk, add `grow=on` alongside `files=home` to expand the private volume at each launch. Capybara counts the volume's unshared storage and free space on the main disk, leaves 512 MiB out of the calculation and caps the result at 256 GiB. It never shrinks the volume. The extra capacity is sparse, so other volumes can still use the free space. Omit `grow` to keep the current size.

When preparing a disk on the host, `go run ./cmd/disk import` skips zero-filled regions after the first transfer. It still reads the entire source image. For a small initial set of files, pack a small image and use `grow=on` to expand it on the target.

**Keep a backup of existing application volumes before upgrading.** Private mounts read the original WFS2 layout and write extended records for new files and directories. Earlier kernels cannot read these records. A heavily fragmented older file can require rewriting before it can store a longer name or independent timestamps. The main disk's shell files and volume names keep their original format.

To inspect a private volume, stop the machine and export the volume to a fresh file. For example, run these commands for the `home` volume above.

```sh
go run ./cmd/disk export apps.img home home.img
go run ./cmd/disk --native check home.img
go run ./cmd/disk --native ls home.img
```

### Buffered writes

**Private native `files=` volumes now buffer ordinary writes by default.** This applies to existing configurations on their next start. A successful `write` means the kernel has accepted the bytes. A crash can still lose recent unsynced data. Applications that depend on a durable result should check the return value of a sync operation before reporting success.

The common case needs no configuration change. To keep the earlier commit-on-every-write policy for one application, add `writeback=off` to its `.vm` file and restart it. For example, to configure `app` with the private volume `home`, use these commands.

```text
write app.vm guest=native image=program files=home cpus=2 writeback=off
start app
```

Remove the option or set `writeback=on` to restore buffering. Raw volumes, the shell filesystem and RAM filesystems have separate I/O paths. A Linux VM manages its own page cache.

#### Choosing a durability boundary

| Application requirement | Linux ABI on Capybara |
| --- | --- |
| Combine ordinary writes | `write`, `pwrite`, `writev`, `pwritev` and `pwritev2` can buffer adjacent data, including partial pages and appends. |
| Commit a transaction | Check [`fdatasync(fd)` or `fsync(fd)`](https://man7.org/linux/man-pages/man2/fsync.2.html). Both wait for the file’s data and WFS2 metadata, including bytes written through another descriptor. |
| Commit every write through one open description | Pass [`O_DSYNC` or `O_SYNC`](https://man7.org/linux/man-pages/man2/open.2.html) at open. Both include the WFS2 metadata commit. Duplicates inherit the setting. `F_SETFL` cannot change it. |
| Commit one vector write | Use [`pwritev2`](https://man7.org/linux/man-pages/man2/readv.2.html) with `RWF_DSYNC` or `RWF_SYNC`. The next ordinary call uses the original flags. `RWF_APPEND` and `RWF_NOAPPEND` also apply only to one call. |
| Bypass the native file data cache | Set `O_DIRECT` at open or with [`F_SETFL`](https://man7.org/linux/man-pages/man2/F_SETFL.2const.html) on a regular file. Capybara still copies through kernel buffers and commits synchronously. For portable Linux code, request durability separately. |
| Commit the mount | [`syncfs(fd)`](https://man7.org/linux/man-pages/man2/sync.2.html) waits on the private volume and reports errors. `sync()` waits and returns zero. |

A database can write its log normally, then call `fdatasync` once for a group of transactions. A database that already requests synchronous writes needs no new setting. Check for short writes and errors, including errors from `close`. A failed deferred commit remains visible on the affected mount until unmount. For a portable file replacement, sync the new file before rename and its parent directory afterwards.

#### Limits and recovery

The [buffer](../kernel/writeback.go) holds up to **2 MiB total** across private mounts. One file can use the entire budget. Up to four files can share it in 512 KiB ranges. When the volume maps leave less than 256 KiB in the mount buffer, even the first write can borrow the shared memory. A large sparse volume needs no extra permanent write buffer. The first write starts a **5 ms** timer. Later writes cannot postpone it. Device waits and time in the kernel can delay completion. Always use a sync call for a durability guarantee.

Capybara commits on a full range, at a 2 MiB boundary, on a conflicting operation, when closing the file and at unmount. A reader or a new private mapping sees the updated file. A read or sync of another file can leave the first file buffered. Operations that need a consistent filesystem view can commit all files. Holes, insufficient memory or disk space, and transfers that do not fit can take the synchronous path.

WFS2 keeps its existing ordering. It flushes changed data before publishing metadata, then flushes the publication. [Append and overwrite recovery tests](../internal/fs/batch_test.go) interrupt writes and flushes and verify the file after remount. Durability depends on the device honoring its write and flush contract.

## Linux ABI coverage

The [Go](../test/native/main.go), [Rust](../test/native/main.rs), [BusyBox and Bun](../test/native_test.go), [Python](../test/python_test.go) and [DuckDB](../test/duckdb_test.go) checks use ordinary Linux executables under QEMU. The table summarizes the paths and limits relevant to those runtimes.

| Area | Implemented paths and limits |
| --- | --- |
| Startup and threads | 16-byte-aligned initial stack, arguments, environment, program headers, page size, hardware capabilities, random bytes, entry point, executable name and vDSO in the auxiliary vector. Linux clone with TLS, thread ID stores and clear-on-exit futex wake, `set_tid_address`, AMD64 `ARCH_SET_FS`, scheduling policy, priority and affinity queries, yield, `sysinfo`, resource usage and file descriptor limits. Up to 128 threads per process. |
| Memory | Demand-paged anonymous mappings, `mprotect`, `munmap`, selected `madvise` operations, `brk` and `mincore`. Private anonymous mappings can shrink, grow in place or move with [`mremap(MREMAP_MAYMOVE)`](https://man7.org/linux/man-pages/man2/mremap.2.html). Private file mappings zero the unused tail of the last page. Access to a whole page beyond the snapshot raises `SIGBUS`. A process can have 256 ranges backed by files or shared anonymous memory. Children can replace inherited mappings independently. File snapshots count toward the family's memory allowance. Within one ELF load segment, `mprotect` can reduce permissions or restore the original ones. Shared file writeback is unavailable. The initial stack is 8 MiB. |
| Shared memory | `MAP_SHARED \| MAP_ANONYMOUS` supports sparse pages and process-shared futexes across fork. Children inherit shared objects, including pages first touched after fork. Up to 256 objects per family. Shared mappings can shrink. `memfd_create` makes the same memory with a descriptor and seals, which programs can pass over Unix sockets. |
| Time and synchronization | Monotonic and real time, process and thread CPU clocks, sleep and absolute deadlines, futex wait/wake, bitsets, [requeue](https://man7.org/linux/man-pages/man2/FUTEX_REQUEUE.2const.html) and [compare-and-requeue](https://man7.org/linux/man-pages/man2/FUTEX_CMP_REQUEUE.2const.html), interval timers and thread-directed profiling signals. CPU accounting and timer delivery have scheduler granularity. |
| Signals | Linux signal actions, thread masks, pending signals, timed waits, suspend, alternate stacks, `kill`, `tkill` and `tgkill` within the application. Return frames live on the user stack, so a handler can leave with `siglongjmp`. Includes asynchronous Go preemption, fault-to-panic handling, stop/continue, `SIGPIPE` and `SIGCHLD`. Repeated pending instances of a signal coalesce, including real-time signals. |
| Subprocesses | Copy-on-write snapshots of private memory on fork, inherited open descriptions, `execve` of a compatible ELF, close-on-exec, `close_range` with flags 0 or `CLOSE_RANGE_CLOEXEC`, process groups, sessions, `waitid` and `wait4`. The Go vfork-style clone suspends the caller until exec or exit and uses a private snapshot. Parent-death notification tracks the parent process. No namespaces or pidfds. Fork requires a process slot and room for page tables and bookkeeping. A later write can need another page. Raw volumes and active shadow mappings preclude fork and exec. |
| Files | Private WFS2 hierarchy, paths relative to directory descriptors, reads and writes at offsets, truncation, append, directory iteration, rename, unlink of open files and empty directories, symlinks, chmod, `utimensat`, `statfs`, `fstatfs` and [`statx`](https://man7.org/linux/man-pages/man2/statx.2.html) with `STATX_BASIC_STATS`. Up to 127 bytes per component, 16 directory levels and 4096 metadata slots. Access, modification and change times are distinct. Reads leave the access time alone. One root identity. Ownership calls accept root or unchanged IDs. No multi-user permission model or hard links. |
| Special files | The executable, `/proc/self/auxv`, descriptor links under `/proc/self/fd` and `/dev/fd`, null, zero, random devices, root user/group entries, hostname, hosts and resolver settings. Network builds can expose the public root bundle at `/etc/ssl/certs/ca-certificates.crt`. The shell's files are outside the application's directory tree. |
| File locks | Advisory `fcntl` byte-range locks owned by a process or open file description and independent whole-file `flock` locks. A process family can hold 256 ranges. Blocking waits support signals. There is no lock deadlock detection. |
| File allocation and vectors | [`fallocate`](https://man7.org/linux/man-pages/man2/fallocate.2.html) with mode 0 allocates and zeroes new blocks up to EOF. Rewrites can need extra space for a copy. [`preadv2` and `pwritev2`](https://man7.org/linux/man-pages/man2/readv.2.html) support the current position with offset -1, polling, synchronous I/O and per-call append overrides. `RWF_NOWAIT` is unsupported. |
| File transfers | [`sendfile`](https://man7.org/linux/man-pages/man2/sendfile.2.html) from a file, [`copy_file_range`](https://man7.org/linux/man-pages/man2/copy_file_range.2.html) between regular files and [`splice`](https://man7.org/linux/man-pages/man2/splice.2.html) with at least one pipe. Stream sockets can send or receive through a pipe. Calls support explicit file offsets and short transfers. Read and write calls on regular files move up to 256 KiB, file copies up to 64 KiB at a time. |
| Descriptors and polling | 4,096 ordinary descriptors per process, 4,096 open descriptions per family shared after dup or fork, pipes with 4096-byte buffers, eventfd with semaphore support, select, pselect6, poll, ppoll and up to 32 independent epoll sets per family. Both edge-triggered and one-shot registrations are supported. Signal-driven I/O with `O_ASYNC` is unavailable. |
| Terminal | `/dev/tty` and `/dev/console`, Linux `TCGETS` and `TCSETS` variants, canonical line editing, echo, EOF, foreground process groups, terminal signals and noncanonical reads with `VMIN` and `VTIME`. The initial window is 80 columns by 24 rows. `/dev/ptmx` and `/dev/pts` are pseudo-terminals. |
| Screen and input | With [`display=on`](desktop.md#interfaces-of-the-kernel), a part of DRM and KMS at `/dev/dri/card0`, and `/dev/input/event0` to `event2`. |
| Networking | IPv4 TCP and UDP, blocking and nonblocking I/O, timeouts, vector I/O, message send/receive, peek and truncation flags, half-close, keepalive and abortive TCP close with zero linger. UDP broadcasts require `SO_BROADCAST`. Live port bindings stay exclusive with `SO_REUSEADDR`. [`TCP_DEFER_ACCEPT`](https://man7.org/linux/man-pages/man7/tcp.7.html) waits for data, EOF or a timeout. `TCP_INFO` returns the original 104-byte layout with unmeasured fields set to zero. `127.0.0.1` stays within the application family even in a `NETWORK=off` build. No IPv6, IP fragment reassembly, arbitrary socket options or timed blocking close. |
| Local sockets | [Unix domain](https://man7.org/linux/man-pages/man7/unix.7.html) streams, datagrams and sequenced packets, including socket pairs, filesystem names, Linux abstract names and automatic binding. A socket path remains until unlinked. Abstract names last for the binding and are local to the process family. |
| Local control messages | `SO_PEERCRED`, `SO_PASSCRED`, `SCM_CREDENTIALS` and `SCM_RIGHTS`. Up to 64 queued control records per application family and 253 descriptors per message. Programs can pass files, pipes and IP sockets. Passing Unix sockets themselves is unsupported to avoid cycles. Use `recvmsg` to receive descriptors, optionally with `MSG_CMSG_CLOEXEC`. Ordinary reads discard them. |

The kernel shares 63 process slots across applications, children, utilities and guests. Each process supports 128 threads. A process family shares its memory allowance, private files and network scope. A shared private frame counts once against that allowance until a writer needs a separate copy. Page tables still cost memory for every child, including children of a process with sparse mappings.

The initial soft and hard `RLIMIT_NOFILE` limits are 4,096. An application can lower them. Descriptors 0 through 4,095 include the three standard streams. Duplicating a descriptor uses a number and shares its open description. After fork a child can have free numbers while every open description is still held by its family. Raw volume handles start at 4,096. The limits on sockets, pipes and epoll sets apply independently.

## Process and system call benchmarks

`make test-scale` boots a disposable machine and runs the [regression program](../test/native/scale.go). It fills the process and descriptor tables, checks descriptor reuse with epoll, exercises private and huge mappings across nested forks and verifies concurrent pipe transfers. A sparse mapping forces page-table allocation to fail partway through fork. The test checks that the parent can keep writing, fork again and exit with all memory returned. With `MMU=shadow` it also checks that 12 simultaneous shadow MMUs can be opened, that a thirteenth fails cleanly and that all 12 can be reused after exit. `make test-processes` also fills all 63 slots with separate applications.

`make CPUS=4 bench-scale SCALE_RUNS=5` runs the [benchmark](../test/bench/scale.go) on five fresh boots. Each launch measurement warms up once, then times 20 launches of the same executable through `/proc/self/exe`, including exec and wait. The parent touches every page of an extra 0, 16, 64 or 128 MiB before timing. Compare milliseconds per child at the same parent size.

For the system call measurements, each worker makes 300,000 raw calls. The clock test enters the kernel directly to bypass the vDSO. Each worker has its own pipe. `F_GETFD` reads descriptor flags and `F_SETFD` changes only the close-on-exec flag. `F_SETFL` toggles nonblocking mode on the open description. Duplicates and children see the same status flags. Concurrent callers replace both mutable status bits with one aligned store while the descriptor table is held for reading. The `umask` workers all exchange the same process-wide mask. The regression program checks for lost updates, fork inheritance and the permissions of new files, directories and Unix sockets.

Use `make CPUS=8 bench-scale SCALE_CALL=umask SCALE_RUNS=12` for a longer run of one call. This skips the launches and makes 3,000,000 calls per worker at each worker count. The other choices are `getpid`, `getppid`, `clock_gettime`, `F_GETFD`, `F_SETFD` and `F_SETFL`. Compare median aggregate calls per second at a fixed CPU count. Use `ARCH=amd64` for AMD64. The same `scalebench.elf` runs on Linux of the matching architecture. See the [comparison with Linux](kernel-scaling.md) for results and limitations.

## Pipe throughput

Run `make bench-pipe PIPE_RUNS=5` for five fresh ARM64 boots, or `make ARCH=amd64 CPUS=4 bench-pipe PIPE_RUNS=5` for AMD64. The [program](../test/bench/pipe.go) runs one, two, four and eight workers, up to the CPU count visible to the application. Each worker writes 1 KiB to its own pipe, reads it back and checks every byte, 40,000 times. Compare the median aggregate round trips per second on the same machine. Boot and pipe setup are outside the timed loop.

This measures how independent system calls scale. With a private pipe no other thread needs waking. Full transfers of up to 4 KiB can run in parallel on separate pipes when the user buffers are resident and the transfer requires no fault or notification. The [pipe implementation](../kernel/pipe.go) still checks for blocked readers and writers in the process family and wakes the home CPU for possible poll and splice waiters. `make test-native` checks blocking reads and writes, select, ppoll, epoll and splice separately. It also checks pipes inherited across exec.

## Memory, futex and storage benchmarks

Run these targets separately for comparable timings. `SCALE_RUNS` counts fresh boots.

```sh
make CPUS=8 bench-memory SCALE_RUNS=6
make CPUS=8 bench-futex SCALE_RUNS=6
make CPUS=8 bench-stdlib SCALE_RUNS=4
make CPUS=4 bench-rewrite SCALE_RUNS=6
make CPUS=4 bench-rewrite WRITEBACK=off SCALE_RUNS=6
```

The [memory program](../test/bench/memory.go) checks dense, interleaved and sparse first writes. The [futex program](../test/bench/futex.go) separates token exchanges from wakes that must find a queued thread. With multiple pairs, time per operation divides elapsed time by all completed operations. The standard benchmarks use Go’s `runtime`, `sync` and `net` test binaries.

The [rewrite program](../test/bench/rewrite.go) changes every byte and verifies the whole file before and after each pass. Each case times 64 MiB of positioned writes and syncs, using a 16 or 64 MiB file. It varies transfer size, application buffer alignment, vector length and sync interval. The [comparison](parallel-performance.md) uses the same executable on Linux.

`make test-native` includes [abrupt emulator stops](../test/native_test.go) with a private volume mounted. The test checks both filesystems and reads the stored pages directly from the exported image. Use `make ARCH=amd64 test-native` for x86-64.

### SQLite recovery and throughput

`make test-sqlite` and `make bench-sqlite` run the same [single-writer test](../test/sqlite_test.go). Each run starts a fresh disk for each journal mode. The [SQLite client](../test/bench/sqlite/main.c) uses `synchronous=FULL` with DELETE, PERSIST and WAL. It commits 128 transactions of 32 rows and another 16 of 256 rows. The reported rates include the updates and commits. WAL uses exclusive locking and measures commits before checkpointing.

The client spills an uncommitted update to all 4,096 rows. The test kills QEMU, checks both WFS2 filesystems and boots the same disk. SQLite must pass `integrity_check`, retain both committed updates to every row and roll back the last transaction. A stopped VM leaves the host and drive powered.

```sh
make CPUS=4 bench-sqlite SCALE_RUNS=3
make CPUS=4 bench-sqlite WRITEBACK=off SCALE_RUNS=3
make ARCH=amd64 CPUS=4 test-sqlite
```

The [Dockerfile](../test/bench/sqlite/Dockerfile) uses Debian’s static SQLite library for the target CPU. Set `SQLITE_ELF=/absolute/path/to/sqlite` to supply a prebuilt copy of the test client. The client counts successful `pwrite64` and `fdatasync` calls through linker wrappers. It needs SQLite built with those interfaces.

## Checking a Go release

The runtime audit covers Go 1.26.0 and 1.27.5. Both releases declare the same 33 Linux syscall numbers in the ARM64 runtime assembly and 34 in the AMD64 assembly. All have dispatcher entries. The extra AMD64 call uses `arch_prctl(ARCH_SET_FS)` for thread-local storage. The standard library and application dependencies make additional calls. Check these files under `$(go env GOROOT)/src`.

- `runtime/sys_linux_{arm64,amd64}.s`, `runtime/os_linux.go` and `runtime/defs_linux_*.go` for raw calls, TLS, auxiliary data, clocks, affinity and signal structures.
- `runtime/signal_unix.go`, `runtime/signal_linux_*.go` and `runtime/netpoll_epoll.go` for signal context changes, asynchronous preemption, profiling and the epoll wakeup path.
- `syscall/exec_linux.go`, `os/pidfd_linux.go`, `os/wait_waitid.go` and `os/root_unix.go` for child setup, wait fallbacks and directory-relative file access. Unsupported probes such as `pidfd_open` and `clone3` return `ENOSYS`. A normal `os/exec.Command` can use clone, a close-on-exec error pipe and the PID-based wait path.
- `internal/poll`, `net/splice_linux.go` and `os/zero_copy_linux.go` for `io.Copy` between files, pipes and sockets. Check how each path handles a short count, end of input, `EAGAIN` and errors that cause a fallback to buffered copies.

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

To exercise the same Go probe on QEMU's [Raspberry Pi 4](raspberry-pi.md) model, build it first and pass it to the board tests. The board target also builds the guest cards and needs the [guest prerequisites](machines.md).

```sh
make ARCH=arm64 native-test-program
make ARCH=arm64 test-pi4 PI_TESTS=TestNative TEST_NATIVE="$PWD/build/native.elf" TEST_TIMEOUT=12m
```

To check the Python and DuckDB example on an emulated SD card, first build the [ARM64 CLI](#duckdb). The following tests exercise the CLI directly, launch it twice through Python, and check watchdog recovery on a separate disposable disk.

```sh
make ARCH=arm64 WITH_DUCKDB=1 build/cpython/duckdb.img
make ARCH=arm64 test-pi4 PI_TESTS='TestDuckDB|TestPython|TestHang' \
  TEST_PYTHON="$PWD/build/cpython" TEST_PYTHON_DUCKDB=1 \
  TEST_DUCKDB="$PWD/build/duckdb/duckdb-arm64-static" TEST_LONG=1 TEST_TIMEOUT=12m
```

The [Pi 5 emulator](raspberry-pi.md) can run these tests with `test-pi5` and `PI5_QEMU`. Emulation exercises the board drivers. Real cards, firmware and storage controllers can behave differently.

## Upstream tests

The [integration runner](../test/upstream_test.go) runs selected tests from each project inside Capybara. It checks the reported results and exit code, and verifies that the machine gets its free memory back after every group. These are targeted compatibility checks. They do not run the entire upstream suites. Use `ARCH=amd64` to change CPU or `NETWORK=off` to exercise only the local stack.

Run `make test-busybox` first and pass `BUSYBOX_ELF=build/busybox-native` to the Go and Bun targets to add four Go process-group and exec tests using `/bin/cat` and a Bun test spawning `/bin/echo` 60 times. On AMD64 use `build/amd64/busybox-native`.

### Go standard library

```sh
make test-go-stdlib
make ARCH=amd64 NATIVE_GO='GOTOOLCHAIN=go1.26.0 go' test-go-stdlib
```

The target cross-compiles the toolchain's `os`, `os/exec`, `os/signal`, `syscall`, `net`, `time` and `runtime` tests with `go test -c`. It includes timezone data, the directory fixture for `TestReaddirSmallSeek` and the original text fixture for `TestSendfile`. Most groups use short mode. The selected network cases use local peers and enable wildcard listeners. The runner reports top-level tests, so an IPv6 or external-tool subtest can still skip inside a passing test. Four selected tests first appear in Go 1.27.

The regular run includes Go's `copy_file_range`, `sendfile`, descriptor-passing and `splice` tests with transfers up to 1 MiB in `TestSplice`. Run `make TEST_LONG=1 test-go-stdlib` to include five more `TestSplice` cases. Each moves 1 GiB between TCP, Unix sockets or a file sink. Software emulation can take several minutes.

Use `make test-go-dynamic-stdlib` to run the same selection as pure Go PIEs with the musl interpreter. Add `LIBC=glibc` to use the GNU loader. The target uses the same Docker Buildx fixtures as `test-dynamic`. The Go binaries contain no cgo code.

### Rust standard library

```sh
rustup component add rust-src
rustup target add aarch64-unknown-linux-musl
make test-rust-stdlib
```

Use the same toolchain for Cargo, `rustc`, `rust-src` and the musl target. The target copies unmodified tests from `library/std/tests` to the build directory. Cargo fetches the [pinned test dependencies](../test/native/rust-stdlib/Cargo.lock) on first use. The selection covers pipes, process spawning, directory creation, the environment, thread-local storage, barriers, once and channels in Rust 1.98.1. The multithreaded environment test is marked for Miri only. Set `RUST_TESTS` to the source directory if it is installed separately.

For GNU Linux, run `make test-rust-dynamic-stdlib`. Docker Buildx installs the matching `rust-src` component inside the build container, compiles the same tests for the selected CPU and packages glibc with its loader. Use `ARCH=amd64` for x86-64.

### CPython standard library

```sh
make test-python
make test-python-stdlib
```

The first target tests the REPL and runs a script twice to check process locks, shared memory across fork, blocking pipe transfers, queued descriptors, asyncio, signals and persistent SQLite data. The second runs selected CPython 3.15.3 modules with `python -m unittest`. They cover polling, forks and threads, socket servers, ancillary data, vectored I/O, metadata, anonymous mappings, file transfers, signals, file locking, temporary files, SQLite, JSON and compression. The runner installs BusyBox as `/bin/sh` and `/bin/sleep` for the poll tests. It reports upstream skips separately, including unavailable selector backends and tests that require a non-root user.

Run `make test-python-dynamic` and `make test-python-dynamic-stdlib` for the corresponding GNU builds. The first also imports the binary DuckDB wheel. The second obtains the upstream tests from the matching full CPython archive because the stripped distribution omits them. The interpreter searches its own standard library before that test archive.

### DuckDB SQL logic tests

Use the [optional build](../test/native/duckdb/Dockerfile) with its test stage and the matching source checkout.

```sh
docker buildx build --platform linux/arm64 --target test-runner \
  --output type=local,dest=build/duckdb test/native/duckdb
src=$(mktemp -d)
git clone --depth 1 --branch v2.0.1 https://github.com/duckdb/duckdb.git "$src"
make test-duckdb-upstream DUCKDB_SRC="$src"
```

The [test](../test/duckdb_test.go) runs DuckDB's [SQL logic test runner](https://duckdb.org/docs/current/dev/sqllogictest/overview) on a private disk. Its 27 regular upstream cases cover transactions, storage restarts, Unicode filenames, indexing, constraints, joins, window functions and aggregates. The runner is separate from the CLI.

The same target runs the upstream TPC-H test at scale factor 0.01. DuckDB 2.0.1's two loops omit query 9, so a [supplemental case](../test/native/duckdb/tpch.test) runs it with the same setup. All 22 queries are checked against DuckDB's own answer files. The expected total is 4,147 assertions in 29 cases. This checks correctness and makes no performance claim.

### Bun upstream tests

Use the matching source tree and the [static executable](#bun). These commands keep the source outside the Capybara checkout.

```sh
src=$(mktemp -d)
git clone --depth 1 --branch bun-v1.5.0 https://github.com/oven-sh/bun.git "$src"
make test-bun-upstream BUN_SRC="$src" BUN_ELF=build/bun/bun-arm64-static
```

This runs unmodified Bun and Node compatibility test files with `bun test`, including local HTTP servers, headers and cookies, form data, streams, directory iteration and symlinks. The tests use a private volume and need no external server.
