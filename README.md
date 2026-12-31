# Capybara OS

Capybara is a Go operating system. On QEMU it boots on ARM64 and AMD64 to a serial shell with a persistent disk and IPv4 networking. It also runs several [Roomette](https://github.com/adrianliechti/roomette) guests with Linux side by side, with persistent disks, port forwarding or an address of their own in your network, and management over [SSH and SFTP](docs/machines.md#use-ssh-and-sftp), in a [web console](docs/machines.md#use-the-web-console) or through [Mole](docs/machines.md#use-mole-for-temporary-access). See [Run and manage virtual machines](docs/machines.md).

For a **Raspberry Pi 4 or 5**, `task build:pi` builds [SD cards](docs/raspberry-pi.md) with the same system. They run on a physical Pi 5. The Pi 4 has only been emulated so far.

For a **cloud server**, see [Capybara on a Hetzner Cloud server](docs/hetzner.md).

An experimental [desktop](docs/desktop.md) shows Wayland windows, a terminal and a browser. `make run-desktop` starts it in QEMU.

## Run in QEMU

The Go module is `github.com/adrianliechti/capybara`. From its root directory, choose an image.

| Command | Shell | Required checkout |
| --- | --- | --- |
| `task run:arm64` | `capybara:/>` with Mola and Timmy | `../roomette`, `../mola` and `../timmy` |
| `task run:arm64:base` | `capybara:/>` alone | Capybara only |

`run:amd64`, `run:pc`, `run:pi4` and `run:pi5` boot the same on other machines. `task` lists them all. Mola and Timmy bring an image for each architecture, and Capybara bundles the one that matches.

At `capybara:/>`, `mola` opens Debian. `timmy` prints help. To [run a container](docs/machines.md#run-a-container), choose its image. For example, try a shell and then a web server. Start QEMU with `FORWARD=8080 task run:arm64` to reach the server at `http://localhost:8080`.

```text
timmy run -it alpine
uname -srm
exit
timmy run -d --name web -p 8080:80 nginx
timmy port web
timmy exec -it web sh
exit
ps
```

Mola and Timmy are launchers. A fresh machine has no configured guests. A command starts one on demand. Ctrl-T detaches from its console, `attach web` connects to it, and Ctrl-] stops a stuck guest. Type `poweroff` at the Capybara prompt to close QEMU.

**With a new disk, Capybara first asks for [a password](docs/machines.md#choose-the-password)**. Choosing one starts SSH and SFTP on port 22. Press Enter to stay local and answer at a later boot. Type `ssh` on the machine to see its address and host key fingerprint.

On the [Pi image with host tools](docs/host-shell.md), run `mola` and `timmy` in Zsh. Use `ssh root@HOST` for Zsh or `ssh console@HOST` for the yellow overview. On the display or in an overview session, `exit` returns from Zsh to the overview. Start typing to open a fresh shell, or press F2 for recovery. Run `help` for installed commands and `system help` for host management. The [command table](docs/host-commands.md) shows which names come from Zsh, uutils and Capybara.

**The main filesystem is mounted at `/`.** The shell starts there and shows the current directory in the prompt. Host files persist in `data.img`. Only directories and files you [bind explicitly](docs/machines.md#share-files-with-a-container) are shared with a container. For database files, use a [named volume](docs/machines.md#keep-a-database-on-a-named-volume). Changes elsewhere in a temporary guest go away on exit.

For a [Compose project](docs/machines.md#run-a-compose-project), upload `compose.yaml`, change to its directory and run `timmy compose up -d`. Use `timmy compose ps` and `timmy compose logs` to check on it. `timmy login` and `timmy compose login` share registry credentials until logout or reboot.

## Boot a Linux kernel through /dev/kvm

Use `task run:linux` for ARM64 or `task run:linux:amd64` for x86-64. At the Capybara prompt, type `attach linux`. Try `uname -m` and `/bench`, then `exit` to shut down Linux and `poweroff` to close Capybara.

The [Linux demo](docs/linux.md) builds a small native VMM, Linux and a BusyBox shell with Docker. It boots directly into memory and uses a VirtIO console. The CPU backend is ARM EL2, AMD SVM or Intel VMX. On a Mac with Apple silicon, nested HVF can accelerate ARM64. QEMU emulates x86-64 on that machine.

## Boot Windows 11 ARM64

On an Apple silicon Mac with nested virtualization, run `WINDOWS_ISO=/path/to/Win11_Arm64.iso VIRTIO_ISO=/path/to/virtio-win.iso task run:windows`. Reconnect with `task view:windows`. The [Windows prototype](docs/windows.md) runs QEMU as a native Capybara application using a subset of the ARM64 `/dev/kvm` API. Windows 11 Home booted from NVMe, restarted and reached the internet over VirtIO Ethernet. The [KVM test](test/kvm/main.c) runs a tiny guest without Windows media.

## Run a native application

Capybara runs **static and dynamically linked Linux executables for its own CPU** directly. A dynamic program needs its [loader and shared libraries](docs/native.md#dynamic-linking) on its private volume. For a static Go command, build in the command's directory.

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -buildmode=exe -o /tmp/app.elf .
```

From the Capybara checkout, check the executable, import it to a new disk and boot.

```sh
go run ./cmd/disk check-image /tmp/app.elf arm64
go run ./cmd/disk create apps.img 256
go run ./cmd/disk import-image apps.img program /tmp/app.elf
make run-base ARCH=arm64 DISK=apps.img
```

At `capybara:/>`, enter `write app.vm guest=native image=program`, then `start app` and `log app`. For x86-64 substitute `amd64` for `arm64` throughout.

For an interactive app, add `console=on` to its [saved configuration](docs/machines.md#describe-a-guest) to give it the keyboard and screen at boot. Add `restart=always` for a dedicated console that relaunches after exit. Use `files=home` with a private volume and optionally `grow=on` to expand it as space permits.

The kernel implements a subset of the Linux ABI. A program may start and still need an unsupported system call. The [native application guide](docs/native.md) covers executable formats, cgo, Rust with musl, BusyBox, Bun, Python, DuckDB, persistent files and networking.

To [run Python with the DuckDB extension](docs/native.md#use-duckdb-from-python), use `make python-dynamic-demo` and `make run-base DISK=build/python-dynamic-demo.img`. Enter `attach python` and try `import duckdb`. For the published [DuckDB CLI](docs/native.md#duckdb), use `make duckdb-dynamic-demo` and `make run-base DISK=build/duckdb-dynamic-demo.img`, then `attach duckdb`. Both builds use Docker Buildx.

The smaller [static Python demo](docs/native.md#python) uses `make python-demo` and `make run-base DISK=build/python-demo.img`. With the optional static builds, `make duckdb-demo` prepares a persistent SQL console, `make WITH_DUCKDB=1 python-demo` installs the CLI for Python subprocesses and `make bun-demo` prepares a [TypeScript HTTP server](docs/native.md#serve-a-typescript-file).

## Choose a CPU and execution mode

ARM64 is the default. Set `ARCH=amd64` before any build, run or test command for x86-64.

```sh
task run:arm64
task run:amd64
MMU=software task run:arm64
MMU=shadow task run:amd64
```

| Capybara target | QEMU machine | Default accelerator | `uname -m` in Timmy |
| --- | --- | --- | --- |
| `arm64` | `qemu-system-aarch64`, `virt`, 2 GiB, 4 CPUs | HVF on Apple Silicon, KVM on ARM64 Linux, TCG elsewhere | `aarch64` |
| `amd64` | `qemu-system-x86_64`, `microvm`, 2 GiB, 2 CPUs | KVM on x86-64 Linux, TCG elsewhere | `x86_64` |

Set `MEMORY` (MiB) and `CPUS` (up to 8) to change the machine. `PLATFORM=pc` selects an [emulated PC with UEFI](docs/machines.md#run-on-a-pc).

**`ACCEL` selects how QEMU runs Capybara.** Use `ACCEL=tcg` for software emulation. On ARM64 Linux, `task run:arm64` uses KVM if you can open `/dev/kvm`. A Raspberry Pi 4 or 5 as the host uses TCG, because KVM needs a GICv3 interrupt controller here. If QEMU fails to start on a CPU with two kinds of cores, hold it to one kind with `taskset`. On x86-64 Linux, `task run:amd64` uses KVM if you can open `/dev/kvm`. For `PLATFORM=pc`, set `ACCEL=kvm` yourself. On Apple Silicon, AMD64 runs in software.

**`MMU` selects how Roomette runs Linux applications.** Every combination with `ACCEL` works. `ACCEL` only chooses the default: `shadow` with HVF or KVM, and `software` with TCG. A machine that starts through UEFI (`PLATFORM=pc`, a PC or a server) always uses `shadow`.

| Mode | What runs the application |
| --- | --- |
| `MMU=software` | Roomette translates ARM64 and AMD64 instructions. |
| `MMU=shadow` | Capybara runs matching applications directly on its virtual CPU using separate page tables. With HVF or KVM, Roomette translates them while they mostly make system calls. It always translates the other architecture. |

For example, on Apple Silicon, `MMU=shadow task run:amd64` runs Timmy's x86-64 programs directly on QEMU's **emulated** x86-64 CPU. With HVF or KVM, matching instructions run on hardware. After `exit`, look for the `shadow MMU` counters to confirm that direct execution ran. There they appear only if a program computed for a while, as Roomette translates the others.

## How it fits together

1. QEMU supplies virtual CPUs, memory, a serial terminal and VirtIO devices. Capybara boots first.
2. The Go kernel runs at EL1 on ARM64 or ring 0 on AMD64. It handles interrupts, memory, the disk, TCP/IP and the `capybara:/>` shell.
3. Capybara runs up to 63 user processes on its CPUs. Native applications, their children, Roomette and the network utility share these slots. The utility provides DNS, ping, HTTP(S) and the management service.
4. Roomette runs a WebAssembly Linux kernel. Debian and containers run **inside Linux**. The Mola distribution supplies Bash and system utilities for the target’s architecture. The CLI is built for the selected CPU.

See the [architecture diagram and kernel notes](docs/kernel.md) for the memory map, the syscall boundary and the limits of direct execution.

### Requirements

- Go 1.26 or later for Capybara, GNU Make, and QEMU for your target, including user networking. The tested Roomette checkout requires Go 1.27.4 or later.
- AMD64 uses Clang for the x86-64 reset ROM and UEFI loader. Set `AMD64_CC` to override it. The tests of Timmy and `make test-busybox` download a static BusyBox and check its pinned hash.
- [Task](https://taskfile.dev/) provides the shortcuts in [Taskfile.yml](Taskfile.yml). The [Makefile](Makefile) builds the kernel, packages guest images and starts QEMU. The equivalent run targets are `make run` and `make run-base`.

The bare kernel and disk utility use only local packages and the Go toolchain. The management service uses `x/crypto/ssh` and `pkg/sftp`. The launcher builds in a generated Go workspace with the sibling modules. The first build may download dependencies. It reads `../mola/shell/assets/debian.erofs.zst` and `../timmy/cli/assets/guest.erofs.zst`. Override the checkout paths with `ROOMETTE`, `MOLA` and `TIMMY`. One [launcher](guest/main.go) holds both guests and builds directly against the selected checkouts. Without `../timmy`, it has Mola alone.

For persistent guests, use [Roomette 771c846](https://github.com/adrianliechti/roomette/commit/771c8461adac09d511e5d98d39ec5a33216ab957) or a later revision with the same fix. Roomette mounts the first data disk and Timmy mounts the additional named volumes. Both use ext4's `buffered_iomap` option to prevent a zero-filled tail if a guest stops during an append. Applications still need to sync writes they must keep.

## Try the network

At `capybara:/>`, run the following commands.

```text
net
ping 10.0.2.2
nslookup example.com
wget https://example.com index.html
cat index.html
```

`wget URL` prints a text response of up to 64 KiB. Adding a filename saves the original bytes, up to the size of the disk. A failed request, invalid certificate or interruption leaves the existing file unchanged. Ctrl-C cancels a running network command. The build uses the host's PEM root certificate bundle. Set `CA_BUNDLE` to select another file.

QEMU provides outbound IPv4 through NAT. Its DHCP server gives Capybara `10.0.2.15/24`, gateway `10.0.2.2` and DNS `10.0.2.3`, and the next addresses to [guests with their own](docs/machines.md#give-a-guest-its-own-address). Roomette gives Linux `192.168.127.2` and forwards connections through Capybara. From either shell, `10.0.2.2` reaches services on the host's loopback interface. To forward ports to your computer, use `SSH_PORT=2222 FORWARD="8080 8444" UDP_FORWARD=1053 make run`. These optional listeners bind to `127.0.0.1`. After setting the password in Capybara, connect with `ssh -p 2222 root@127.0.0.1` or `sftp -P 2222 root@127.0.0.1`. Try `ssh -p 2222 root@127.0.0.1 guests --json` for the workload list. Public ICMP echo may be unavailable, so try HTTPS to check Internet access.

Capybara [sets its clock](docs/machines.md#set-the-clock) from a time server. `date` shows the time and where it is from.

In Mola try `curl -fsS https://example.com`. Use `NETWORK=off task run` to omit the network device.

## Try the Capybara filesystem

Plug in an [external USB disk](docs/external-disks.md) to use exFAT, NTFS, ext4 or APFS files directly in the shell and SFTP. Clean, supported volumes mount read-write automatically. Check the mode with `disk`. To switch to read-only, run `disk unmount usb` and `disk mount usb ro` for the appropriate slot. Use `disk test /mnt/NAME` for verified sequential and random file I/O. For a RAM-only test, use `disk test ram /mnt/NAME` for an external filesystem or `disk test ram /` for WFS2.

Use `ls /` for the main disk and `ls /mnt` for other disks. Run `disk` to see [mount paths and UUIDs](docs/machines.md#choose-a-stable-disk-path). [Transfer ordinary files](docs/machines.md#work-with-files) using SFTP. Use [SSH volume transfers](docs/machines.md#back-up-and-restore-volumes) for a guest disk.

Run `task run` and enter these commands at `capybara:/>`.

```text
touch todo
write todo build
append todo  a kernel
cat todo
mkdir lists
mv todo lists/done.txt
cd lists
pwd
ls
reboot
```

After the prompt returns, `cat lists/done.txt` prints `build a kernel`. Try `write lists/done.txt updated` to replace it, `rm lists/done.txt` to delete it and `df` for usage. Use `help` for the full command list.

- `write` and `append` take the literal text after one space following the filename. The two spaces after `todo` above preserve one leading space in the appended text. Neither command adds a newline.
- A line holds 1,024 printable ASCII bytes. Use Backspace to edit, Up to recall the last command, Ctrl-U to clear, or Ctrl-C to cancel.
- On the native WFS2 filesystem, names are case-sensitive and use 1–48 ASCII letters, digits, dots, dashes or underscores. Use `.` for the current directory, `..` for its parent, and `cd` alone to return to `/`. A leading slash starts at the root. Each disk supports paths up to 16 directories deep.
- A WFS2 disk has at least 8 MiB and holds up to 4,096 files and directories. A file can be as large as the free space, which volumes share. `cat` shows the first 64 KiB.

### Inspect a disk on the host

The first run creates a formatted raw image if it is missing. An unknown disk is left untouched. Use `DISK=scratch.img task run` to start with a different image. Run the following with QEMU stopped.

```sh
go run ./cmd/disk ls data.img
go run ./cmd/disk cat data.img lists/done.txt
go run ./cmd/disk put data.img README.md lists/readme
go run ./cmd/disk check data.img
```

`go run ./cmd/disk create new.img` creates a new volume and refuses to replace any existing file. `task clean` removes `build/` and preserves the default disk.

## Build and test

ARM64 artifacts go in `build/` and AMD64 artifacts go in `build/amd64/`. Both targets use the same disk format. Stop one QEMU instance before using its disk with the other.

| Command | Coverage |
| --- | --- |
| `task build:arm64`, `build:amd64` | Build the kernel, the network utility, Mola and Timmy |
| `task build:pi` | Build the [SD cards](docs/raspberry-pi.md) for a Raspberry Pi 4 or 5. Set `PI_USB_C=on` for the [USB-C host port](docs/raspberry-pi.md#usb-c) or `PI_WIFI=on` for [supported USB Wi-Fi adapters](docs/raspberry-pi.md#wi-fi). Both default to `off` |
| `go test ./...` | Host tests for the filesystem, shell, network stack, disk utility, page ranges and ELF loader |
| `make test-media` | Check freshly formatted exFAT, NTFS and ext4 images with independent tools in Docker |
| `make test-media-apfs` | Check APFS edits and space reclamation with macOS `fsck_apfs` |
| `make test-media-apfs-native` | [Mount temporary APFS images on macOS](docs/external-disks.md#apfs-on-macos) to check file contents, metadata, recovery and write refusal |
| `make bench-media-ram MEDIA_RUNS=5` | Compare sequential and random file reads and writes on all five filesystems in RAM |
| `make bench-media` | Measure verified file throughput in host RAM, in the kernel and over QEMU USB |
| `make bench-net`, `make bench-net-pair` | [Measure verified TCP throughput](docs/network-performance.md) against the host or between two isolated QEMU machines |
| `make bench-net-pi4`, `make bench-net-pi5 PI5_QEMU=…` | Run the same transfers through the emulated GENET or Cadence GEM driver |
| `make bench-pipe PIPE_RUNS=5` | [Measure independent pipe reads and writes](docs/native.md#pipe-throughput) on up to eight CPUs |
| `make bench-scale SCALE_RUNS=5` | [Measure child launches and system calls](docs/native.md#process-and-system-call-benchmarks) as parent memory and worker counts grow |
| `task test` | Host tests and QEMU boots, including disk recovery, crashes of the kernel, gateway ping and file downloads from a local server |
| `task test:arm64`, `test:amd64` | The standard suites below on one architecture |
| `task test:pc` | Boot an emulated PC through UEFI and repeat the kernel, storage, management and address tests. Also its screen, SATA disks, USB and other network controllers |
| `task test:updates` | Exercise staged updates and rollback on an emulated PC, including crashes, hangs, corrupt uploads and power loss. `TEST_LONG=1` adds a full default package and separate network and SSH failures |
| `task test:pi4`, `test:pi5` | Boot the SD cards on emulated boards and test storage, networking, keyboard, display, guests and upgrades. `TEST_LONG=1` adds the extended update cases |
| `task test:all` | All of these, except for the Pi 5 |

The suites also run alone, for ARM64 or with `ARCH=amd64` in front.

| Command | Coverage |
| --- | --- |
| `make test-native` | Run a stock Go Linux application directly, including files, fork, exec, signals, profiling, the terminal, descriptor passing and HTTP/2. Check WFS2 append recovery after an abrupt stop |
| `make test-scale` | Check 63 process slots, 4,096 descriptors, copy-on-write, recovery from a failed fork and parallel pipe transfers |
| `make test-rust`, `make test-rust-dynamic` (optional) | Run Rust and launch a Go helper. The static test needs rustc with a musl target. The GNU test uses Docker Buildx |
| `make test-busybox` (optional) | Download a verified static BusyBox and run a shell script with pipes and background processes |
| `make test-desktop-abi`, `make test-desktop` (optional) | Check the [screen, input and pseudo-terminals](docs/desktop.md#interfaces-of-the-kernel) for native programs, then use the whole desktop with its terminal and browser |
| `make test-desktop-gpu` (optional) | Compare what the [GPU of QEMU](docs/desktop.md#rendering) draws with what the CPU would. Needs a computer with OpenGL, or `GPU_DISPLAY=sdl,gl=on` under Xvfb |
| `make test-dynamic` (optional) | Run [dynamically linked C and Go programs](docs/native.md#dynamic-linking), including plugins, threads and subprocesses. Defaults to musl. Use `LIBC=glibc` for glibc |
| `make test-python-dynamic`, `make test-duckdb-dynamic` (optional) | Test GNU Python with the DuckDB wheel and the published musl CLI |
| `make test-python` (optional) | Run [CPython](docs/native.md#python), asyncio, subprocesses and persistent SQLite |
| `make test-duckdb` (optional) | Test the [static DuckDB CLI](docs/native.md#duckdb), transactions, Parquet, CSV and interactive SQL across reboots |
| `make test-bun` (optional) | Run JavaScript, TypeScript, HTTP and subprocess checks with a [static Bun build](docs/native.md#bun) |
| `make test-go-stdlib`, `make test-rust-stdlib`, `make test-python-stdlib`, `make test-bun-upstream`, `make test-duckdb-upstream` (optional) | Run [selected upstream tests](docs/native.md#upstream-tests) inside Capybara |
| `make test-go-dynamic-stdlib`, `make test-rust-dynamic-stdlib`, `make test-python-dynamic-stdlib` (optional) | Run the corresponding upstream tests with a Linux dynamic linker |
| `make vet-guests` | Run Go’s static checks on the bundled management service and the guest launcher for the selected architecture |
| `make test-mola` | Verify that the stock hello example uses the software CPU, then exercise Mola's Debian and restart it |
| `make test-timmy` | Pull from public and private test registries, publish TCP and UDP ports, mount volumes and host files, check append recovery on two disks, restart offline and reject damaged downloads |
| `make test-compose` | Check Compose files, DNS, dependencies, health checks, exec and storage. On QEMU virt and microvm, a run with `MMU=software` also starts concurrent services with the shadow MMU |
| `make test-ssh` | Use OpenSSH and SFTP, verify password and public-key access, attach to guests, forward a local port and upgrade an older management disk |
| `make test-postgres` (optional) | Run the official PostgreSQL image across reboots, then connect from a second service and run SQL via Compose exec |
| `make test-nginx` (optional) | Serve a read-only bind mount with the official Nginx image and update its contents over SFTP while the published port stays live |
| `make test-storage` | Keep Debian's files across a sudden end of the machine, and clone and export the volume of a guest that runs |
| `make test-management` | Import a guest image, back up a live disk, interrupt transfers and verify autostart and crash logs over SSH |
| `make test-addresses` | Give guests their own addresses, connect to them and between them, and check each frame on the wire |
| `make test-processes` | Run hostile programs, parallel work, two guests at once and 100 guest starts and stops, look for lost memory, correct the clock under running programs, and start guests again after errors |
| `make test-mmu` | Run ARM64 → AMD64 → ARM64 Linux programs in both execution modes on the selected target |
| `MMU=shadow task bench` | Count the instructions and device accesses behind system calls, page faults, context switches and process creation in QEMU |

The boot tests create their own disposable images. See [Kernel notes](docs/kernel.md) for the memory map, boot sequence, storage format and limitations.
