# Wingman OS

Wingman is a 64-bit Go operating system for QEMU's ARM `virt` machine. It boots to a serial shell with a persistent disk and IPv4 networking. It can also run [Roomette](https://github.com/adrianliechti/roomette) as a user process and boot Linux inside it.

## Run

From this directory, choose a shell.

| Command | First prompt | Required checkout |
| --- | --- | --- |
| `task run` | `wingman>` | Wingman only |
| `task run:roomette` | `linux#` · BusyBox | `../roomette` |
| `task run:debian` | `debian#` · Bash | `../roomette` and `../mola` |
| `task run:wingman` | `debian#` · Bash with the Wingman CLI | Both above and `../wingman-agent` |

For a quick Linux check, run `task run:roomette`, then type `uname -srm` and `tty`. **Type `exit` in Linux to return to Wingman, then `poweroff` to close QEMU.** Ctrl-] stops a stuck guest. From `wingman>`, run `roomette` or `debian` to start a fresh guest when the corresponding image is loaded. A reboot repeats the original boot mode.

**Wingman files persist in `data.img`. Linux changes are temporary.** The Linux guest has its own filesystem. It can access the network, including services on the host. It has no host directory mount or direct access to Wingman's disk.

## How it fits together

1. QEMU supplies the virtual CPU, memory, serial terminal and VirtIO devices. Wingman is the first OS to boot.
2. The Go kernel runs at ARM's privileged level, EL1. It handles interrupts, memory, the disk, TCP/IP and the `wingman>` shell.
3. Wingman can run one user program at a time at EL0. A small Go utility provides DNS, ping and HTTP(S) for the native shell. The other option is Roomette, a Go virtual machine monitor.
4. Roomette runs Linux. BusyBox, Debian and the optional `wingman` CLI run **inside that Linux guest**. Exiting Linux returns to the same Wingman kernel.

See the [architecture diagram and kernel notes](docs/kernel.md) for the boundaries between these layers.

### Requirements

- Go 1.26 or later for Wingman. The tested Roomette checkout requires Go 1.27.4 and the CLI requires Go 1.27.5 or later.
- GNU Make and `qemu-system-aarch64` with user networking. The virtual machine uses one CPU and 1 GiB of RAM. Apple Silicon defaults to hardware acceleration. Use `ACCEL=tcg task run:wingman` for software emulation, the default on other hosts.
- [Task](https://taskfile.dev/) for the commands above. [Taskfile.yml](Taskfile.yml) provides shortcuts. The [Makefile](Makefile) compiles the custom Go runtime and assembly, tracks build dependencies, packages guest images and launches QEMU. The equivalent targets are `make run`, `make roomette`, `make debian` and `make wingman`.

The kernel and its disk utility use the installed Go toolchain with no external Go modules. The optional guests build in the local Roomette module with `-mod=readonly`. The first guest build may download its dependencies. The Debian build also reads `../mola/shell/assets/debian.erofs.zst`. Set the `ROOMETTE` and `MOLA` environment variables for other checkout paths.

## Run the Wingman CLI

`task run:wingman` cross-compiles `../wingman-agent/cmd/wingman` for Linux ARM64. It boots Debian at `/workspace` with the executable on `PATH`. The CLI waits for you to run it. No host credentials are forwarded.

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

At `wingman>`, run the following commands.

```text
net
ping 10.0.2.2
nslookup example.com
wget https://example.com index.html
cat index.html
```

`wget URL` prints a text response. Adding a filename saves the original bytes to WFS1. A failed request, invalid certificate, interruption or response over 65,536 bytes leaves the existing file unchanged. Ctrl-C cancels a running network command. The build uses the host's PEM root certificate bundle. Set `CA_BUNDLE` to select another file.

QEMU provides outbound IPv4 through NAT. Wingman uses `10.0.2.15/24`, gateway `10.0.2.2` and DNS `10.0.2.3`. Roomette gives Linux `192.168.127.2` and forwards connections through Wingman. From either shell, `10.0.2.2` reaches services on the host's loopback interface. No inbound ports are forwarded. Public ICMP echo may be unavailable, so try HTTPS to check Internet access.

In BusyBox try `wget -qO- http://example.com`. In Debian try `curl -fsS https://example.com`. Use `NETWORK=off task run` or the same prefix on a Linux boot command to omit the network device.

## Try the Wingman filesystem

Run `task run` and enter these commands at `wingman>`.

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

| Command | Coverage |
| --- | --- |
| `task build` | Build `build/kernel.elf` and the network utility |
| `task build:wingman` | Cross-compile just the Linux CLI to `build/wingman` |
| `go test ./...` | Host tests for the filesystem, shell, network stack, disk utility, page ranges and ELF loader |
| `task test` | Host tests and QEMU boots, including disk recovery, gateway ping and file downloads from a local server |
| `task test:roomette` | Boot the unmodified upstream hello example, then exercise the interactive Linux console and restart the guest |
| `task test:debian` | Boot Mola's Debian image, test Bash, exit to Wingman and launch BusyBox |
| `task test:wingman` | Verify the CLI, sandbox, and a conversation with a local mock gateway using a disposable token |

The boot tests create their own disposable images. See [Kernel notes](docs/kernel.md) for the memory map, boot sequence, storage format and limitations.
