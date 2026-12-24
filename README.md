# Capybara OS

Capybara is a Go operating system. On QEMU it boots on ARM64 and AMD64 to a serial shell with a persistent disk and IPv4 networking. It also runs several [Roomette](https://github.com/adrianliechti/roomette) guests with Linux side by side, with persistent disks, port forwarding and remote management. See [Run and manage virtual machines](docs/machines.md).

For the **Raspberry Pi 5**, see the [microSD and HDMI guide](docs/raspberry-pi.md). Run `make pi5` to build a standalone image with the Capybara shell, a RAM filesystem, USB keyboard input and wired Ethernet, or `make run-pi5` to try it in QEMU. For the optional [LAN console](docs/raspberry-pi.md#connect-from-a-mac), type `remote on` at the Pi prompt and run the displayed `nc` command on your Mac. The image still needs testing on a physical Pi 5.

## Run in QEMU

The Go module is `github.com/adrianliechti/capybara`. From its root directory, choose a shell.

| Command | First prompt | Required checkout |
| --- | --- | --- |
| `task run` | `capybara>` | Capybara only |
| `task run:roomette` | `linux#` · BusyBox | `../roomette` |
| `task run:debian` | `debian#` · Bash | `../roomette` and `../mola` |
| `task run:wingman` | `debian#` · Bash with the Wingman CLI | Both above and `../wingman-agent` |

For a quick Linux check, run `task run:roomette`, then type `uname -srm` and `tty`. **Type `exit` in Linux to return to Capybara, then `poweroff` to close QEMU.** Ctrl-] stops a stuck guest. From `capybara>`, run `roomette` or `debian` to start a fresh guest when the corresponding image is loaded. A reboot repeats the original boot mode.

**Capybara files persist in `data.img`. Changes in these Linux guests are temporary.** A guest with a [volume](docs/machines.md) keeps them. The Linux guest has its own filesystem. It can access the network, including services on the host. It has no host directory mount or direct access to Capybara's disk.

## Choose a CPU and execution mode

ARM64 is the default. Set `ARCH=amd64` before any build, run or test command for x86-64.

```sh
task run:roomette
ARCH=amd64 task run:roomette
MMU=shadow task run:roomette
ARCH=amd64 MMU=shadow task run:roomette
```

| Capybara target | QEMU machine | Default accelerator | BusyBox `uname -m` |
| --- | --- | --- | --- |
| `arm64` | `qemu-system-aarch64`, `virt`, 1 GiB, 4 CPUs | HVF on Apple Silicon, TCG elsewhere | `aarch64` |
| `amd64` | `qemu-system-x86_64`, `microvm`, 2 GiB, 2 CPUs | TCG | `x86_64` |

Set `MEMORY` (MiB) and `CPUS` (up to 8) to change the machine. `PLATFORM=pc` selects an [emulated PC with UEFI](docs/machines.md#run-on-a-pc).

**`ACCEL` selects how QEMU runs Capybara.** Use `ACCEL=tcg` for software emulation. On an x86-64 Linux machine with access to KVM, use `ARCH=amd64 ACCEL=kvm task run:roomette`. On Apple Silicon, AMD64 runs in software.

**`MMU` selects how Roomette runs Linux applications.** These modes work independently of `ACCEL`.

| Mode | What runs the application | Required Roomette checkout |
| --- | --- | --- |
| `MMU=software` (default) | Roomette translates ARM64 and AMD64 instructions. | Works with the existing software CPU, including revision `9af0843`. |
| `MMU=shadow` (experimental) | Capybara runs matching applications directly on its virtual CPU using separate page tables. On ARM64 with HVF, Roomette translates them while they mostly make system calls. It always translates the other architecture. | A revision after [`5a9fca0`](https://github.com/adrianliechti/roomette/commit/5a9fca016c3dcda6aaaca8524d311b9d9e677d52), which finds the shadow MMU by itself. An older one translates. |

For example, on Apple Silicon, `ARCH=amd64 MMU=shadow task run:roomette` runs x86-64 BusyBox directly on QEMU's **emulated** x86-64 CPU. On ARM64 with HVF, matching instructions run on hardware. After `exit`, look for the `shadow MMU` counters to confirm that direct execution ran. On ARM64 with HVF they appear only if a program computed for a while, as Roomette translates the others.

## How it fits together

1. QEMU supplies virtual CPUs, memory, a serial terminal and VirtIO devices. Capybara boots first.
2. The Go kernel runs at EL1 on ARM64 or ring 0 on AMD64. It handles interrupts, memory, the disk, TCP/IP and the `capybara>` shell.
3. Capybara runs up to 12 user processes, each on one of the CPUs. The network utility provides DNS, ping, HTTP(S) and the management service. The others are Roomette guests.
4. Roomette runs a WebAssembly Linux kernel. BusyBox, Debian and the optional `wingman` CLI run **inside Linux**. The Mola distribution supplies ARM64 Bash and system utilities on both targets. The CLI is built for the selected CPU.

See the [architecture diagram and kernel notes](docs/kernel.md) for the memory map, the syscall boundary and the limits of direct execution.

### Requirements

- Go 1.26 or later for Capybara, GNU Make, and QEMU for your target, including user networking. The tested Roomette checkout requires Go 1.27.4 and the CLI requires Go 1.27.5 or later.
- AMD64 uses Clang for the x86-64 reset ROM and UEFI loader. Set `AMD64_CC` to override it. AMD64 Linux images also use `curl`, `ar`, `tar` with xz support, and `sha256sum` or `shasum` for [Debian's static BusyBox](https://packages.debian.org/trixie/amd64/busybox-static/download). The build checks the pinned package hash. Supply `BUSYBOX_DEB` for an offline build.
- [Task](https://taskfile.dev/) provides the shortcuts in [Taskfile.yml](Taskfile.yml). The [Makefile](Makefile) builds the kernel, packages guest images and starts QEMU. The equivalent run targets are `make run`, `make roomette`, `make debian` and `make wingman`.

The kernel and disk utility have no external Go dependencies. Optional guests build with `-mod=readonly` in the sibling Roomette module. The first build may download dependencies. The Debian build reads `../mola/shell/assets/debian.erofs.zst`. Override the checkout paths with `ROOMETTE` and `MOLA`. One [launcher](guest/main.go) serves both modes and builds directly against the selected checkout. `MMU=shadow` adds the build tag `accel`, with which Roomette uses the backend of the system it runs on.

## Run the Wingman CLI

`task run:wingman` cross-compiles `../wingman-agent/cmd/wingman` for Linux on the selected CPU. It boots Debian at `/workspace` with the executable on `PATH`. The CLI waits for you to run it. No host credentials are forwarded.

At `debian#`, set the gateway yourself. For a gateway listening on port 4242 on the computer running QEMU, use the following. Substitute your HTTPS gateway URL for a remote service.

```bash
export WINGMAN_URL=http://10.0.2.2:4242
read -rs -p 'Wingman token> ' WINGMAN_TOKEN
echo
export WINGMAN_TOKEN
wingman
```

Skip the token steps if your gateway allows anonymous access. The hidden prompt keeps the token out of terminal history. The workspace, variables and agent sessions disappear when Linux exits.

Set `WINGMAN_AGENT` to change the source checkout. This build also uses `curl` and `sha256sum` or `shasum` to fetch and verify the pinned Debian ARM64 Bubblewrap package for the agent's sandbox. Set `BWRAP_DEB` to an existing copy for an offline build. The CLI and package are mounted read-only from the guest image.

## Try the network

At `capybara>`, run the following commands.

```text
net
ping 10.0.2.2
nslookup example.com
wget https://example.com index.html
cat index.html
```

`wget URL` prints a text response. Adding a filename saves the original bytes to WFS1. A failed request, invalid certificate, interruption or response over 65,536 bytes leaves the existing file unchanged. Ctrl-C cancels a running network command. The build uses the host's PEM root certificate bundle. Set `CA_BUNDLE` to select another file.

QEMU provides outbound IPv4 through NAT. Capybara uses `10.0.2.15/24`, gateway `10.0.2.2` and DNS `10.0.2.3`. Roomette gives Linux `192.168.127.2` and forwards connections through Capybara. From either shell, `10.0.2.2` reaches services on the host's loopback interface. QEMU forwards no inbound ports unless you set `API_PORT` or `FORWARD`. Public ICMP echo may be unavailable, so try HTTPS to check Internet access.

In BusyBox try `wget -qO- http://example.com`. In Debian try `curl -fsS https://example.com`. Use `NETWORK=off task run` or the same prefix on a Linux boot command to omit the network device.

## Try the Capybara filesystem

Run `task run` and enter these commands at `capybara>`.

```text
touch todo
write todo build
append todo  a kernel
cat todo
mv todo done.txt
ls
reboot
```

After the prompt returns, `cat done.txt` prints `build a kernel`. Try `write done.txt updated` to replace it, `rm done.txt` to delete it and `df` for usage. Use `help` for the full command list.

- `write` and `append` take the literal text after one space following the filename. The two spaces after `todo` above preserve one leading space in the appended text. Neither command adds a newline.
- A line holds 1,024 printable ASCII bytes. Use Backspace to edit, Up to recall the last command, Ctrl-U to clear, or Ctrl-C to cancel.
- WFS1 has a single directory with 63 files of up to 64 KiB each. Names are case-sensitive and use 1–48 ASCII letters, digits, dots, dashes or underscores. The names `.` and `..` are reserved.

### Inspect a disk on the host

The first run creates a formatted raw image if it is missing. An unknown disk is left untouched. Use `DISK=scratch.img task run` to start with a different image. Run the following with QEMU stopped.

```sh
go run ./cmd/disk ls data.img
go run ./cmd/disk cat data.img done.txt
go run ./cmd/disk check data.img
```

`go run ./cmd/disk create new.img` creates a new volume and refuses to replace any existing file. `task clean` removes `build/` and preserves the default disk.

## Build and test

ARM64 artifacts go in `build/` and AMD64 artifacts go in `build/amd64/`. Both targets use the same WFS1 format. Stop one QEMU instance before using its disk with the other.

| Command | Coverage |
| --- | --- |
| `task build` | Build `build/kernel.elf` and the network utility |
| `task build:wingman` | Cross-compile just the Linux CLI to `build/wingman` |
| `go test ./...` | Host tests for the filesystem, shell, network stack, disk utility, page ranges and ELF loader |
| `task test` | Host tests and QEMU boots, including disk recovery, gateway ping and file downloads from a local server |
| `task test:roomette` | Verify the stock hello example uses the software CPU, then exercise BusyBox and restart the guest |
| `task test:mmu` | Run ARM64 → AMD64 → ARM64 Linux programs in both execution modes on the selected target |
| `MMU=shadow task bench` | Count the instructions and device accesses behind system calls, page faults, context switches and process creation in QEMU |
| `task test:processes` | Run hostile programs, parallel work, two guests at once and 100 guest starts and stops, and look for lost memory |
| `task test:storage` | Keep Debian's files across a sudden end of the machine |
| `task test:management` | Install and use a guest over the network only |
| `task test:pc` | Boot an emulated PC through UEFI and repeat the storage and management tests |
| `task test:architectures` | Run the kernel, Roomette and MMU tests on both QEMU machines |
| `task test:debian` | Boot Mola's Debian image, test Bash, exit to Capybara and launch BusyBox |
| `task test:wingman` | Verify the CLI, sandbox, and a conversation with a local mock gateway using a disposable token |

The boot tests create their own disposable images. See [Kernel notes](docs/kernel.md) for the memory map, boot sequence, storage format and limitations.
