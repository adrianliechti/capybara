# Zsh on the host

The optional host tools for ARM64 and x86-64 add a static Zsh 5.9.3 shell, selected Rust utilities and Go management commands to the default image of a Pi or a PC. Zsh runs Mola and Timmy directly. See the [command and provider table](host-commands.md).

## Connect

Replace `HOST` with the address shown on the Pi. Check the host key fingerprint with `system ssh` on the Pi before signing in for the first time.

| Command | Opens | How to leave |
| --- | --- | --- |
| `ssh root@HOST` | Zsh | `exit` or Ctrl-D disconnects |
| `ssh console@HOST` | Yellow overview, independent of HDMI | `exit` from either shell returns to the overview. Ctrl-D there disconnects |
| `ssh -t root@HOST console` | Go recovery console | `exit` or Ctrl-D disconnects |

`console` is an interactive alias for the same administrator. It accepts the root password or an authorized key. Use `root` for direct commands, scripts, SFTP and port forwarding.

On the physical console, the first boot asks for setup before starting Zsh. A configured Pi goes straight to Zsh. The HDMI screen shows the build, board and network address. The SSH command appears when the server is listening. Start typing at the first prompt and the summary shrinks to one line. The first key goes to Zsh. Setup questions and startup warnings take priority over the summary. The serial line keeps the detailed boot output.

Both the local and SSH prompts start at `root@capybara:/#`. Try these read-only commands.

```sh
help
echo "$ZSH_VERSION $USER $HOME $SHELL"
ls -la /
df -hT
system disk
system volume
system net
system ssh
system update
system logs -n 20
system guests --json
system ps | grep sshd
```

Each SSH channel has its own working directory, input and output. SSH supports interactive editing, terminal resizing, Ctrl-C, separate stderr for commands without a terminal, binary streams and the command's exit status. A script piped to `ssh -T root@HOST` runs with Zsh reading stdin. Closing the channel ends its shell and remaining children.

Zsh starts with `-f`, `HOME=/`, `PATH=/bin`, `TERM=capybara`, `LC_ALL=C` and UTC. The read-only entry at `/etc/terminfo/c/capybara` describes cursor movement and visibility, the alternate screen and 256 colors. The local display uses Capybara's terminal emulator. SSH sessions with a terminal use the same set of capabilities and accept window size changes from the client.

If you change the console's capabilities, update [capybara.ti](../tools/host-shell/capybara.ti) and run `sh tools/host-shell/terminfo.sh` with `tic` installed. The generated entry in `kernel/hostterm.go` is part of the kernel, so normal builds require no external terminal database.

`/bin` is read-only. Only bundled programs can run through `execve` in this shell. Use `zsh script` for a text file, or use the management console to launch a native guest. Zsh can run `system` in a pipeline, redirect its output or test its exit status.

## Run a guest

Use these commands at the Zsh prompt on the Pi or over SSH.

```sh
mola
# In Debian, type exit to shut down and return to Zsh.
timmy help
timmy run -it alpine sh
```

`mola` starts the bundled Debian guest. `timmy` alone displays usage. A Timmy run needs an image name and may download the container on first use. Commands run from the current directory, so `timmy compose up` finds the local Compose file. Ctrl-T detaches and leaves the guest running. Reconnect with `ssh -t root@HOST 'attach NAME'` or use `attach NAME` in recovery. Use `system guests` to see running guests.

Pipes receive the guest console output. The launcher sends its download progress and errors to standard error. Foreground commands return the guest's exit status. A direct SSH invocation such as `ssh -t root@HOST mola` runs the same launcher. On an image built without Zsh, the original console still provides the bundled guest commands.

## Management and recovery

- At the physical Zsh prompt, `exit` or Ctrl-D on an empty line restores the overview and a fresh shell at `/`. Press F2 on the overview or Ctrl-] in the local shell to open the Go recovery console at `capybara:/>`. Type `zsh` there to return.
- In an SSH overview, type to enter Zsh or press F2 for recovery. Ctrl-] at the overview also works if your terminal reserves F2. Closing this session leaves HDMI and other SSH sessions alone.
- The Go shell remains available when the boot tools fail to load, storage fails to mount or repeated crashes trigger recovery. A requested foreground guest still takes priority.
- `ssh -t root@HOST console` opens the Go shell directly. Use it for `disk label`, volume changes, guest consoles and power operations. Choose or change the password at the physical recovery prompt. Run `help` for the available commands.
- Direct management commands such as `ssh root@HOST 'disk --json'` keep the management protocol. See the [dispatch list](host-commands.md#direct-ssh-commands). The SFTP subsystem and binary volume streams bypass Zsh.
- `system net` reports the configuration obtained by DHCP and packet counters. It has no static-address setter. `system ssh off` immediately disconnects remote clients. Use `system ssh on` locally or `ssh on` at the recovery prompt to restore access.
- `system nfs on` starts the [NFSv4.2 server](nfs.md). Each export needs an explicit client rule. Only share files on a trusted network with TCP 2049 restricted by a firewall.
- Stage an update with SFTP following the [update instructions](machines.md#update-capybara). `system update check` verifies the package. An explicit `reboot` from the Go console or a direct SSH command installs it. The previous slot remains available through the management console's `update switch` after the trial.

## System log

Successful mounts and firmware confirmations go to `system logs`. Disk errors and rollback warnings still appear on the console. Each line starts with the number of seconds since boot. The log holds up to 1 MiB in RAM. When full it drops the oldest complete entries, and a reboot starts a fresh log. It records selected kernel events and excludes shell input, guest output and SSH traffic.

```sh
system logs
system logs -n 50
system logs | grep -i 'usb disk'
```

The recovery command `logs` shows the latest 50 entries. Use `log NAME` in recovery to see a guest's output. The separate `crash.log` still records crash information across restarts.

## Where files live

| Path | Backing storage |
| --- | --- |
| `/` | Main WFS2 filesystem. On a Pi booting from its own SD card, host files and named volumes occupy the data region after the boot slots |
| `/mnt/storage` | A second WFS2 device labelled `storage`. An unlabelled device gets `/mnt/disk-` followed by the first eight UUID characters |
| `/mnt/SHARE` | An [external filesystem](external-disks.md) labelled `SHARE`. Use `system disk` to find the actual path, including names such as `/mnt/disk-1234-ABCD` |
| `/mnt/by-uuid/ID` | A filesystem UUID or a Windows volume serial number. A link points to the main mount when its name is unique. When labels collide, a unique ID still opens the filesystem |
| `/.volumes`, `/mnt/storage/.volumes` | Lists of named block volumes on each filesystem. Use management commands and the SSH volume streams for their contents |
| `/bin` | Static programs from the selected firmware slot, unpacked into reserved RAM at boot |
| `/dev`, `/proc`, `/etc` | Small virtual views including devices, process descriptors, mount information, hostname, DNS and trust roots |

In `ls -la`, a WFS2 directory's size is the byte length of its visible Linux directory entries, including `.` and `..`. External filesystems supply their own directory sizes. Use `du` for disk usage. Firmware programs and static configuration carry the image build time. Filesystem roots and runtime directories use the time they became available. For older WFS2 files without stored timestamps, the mount time is a fallback. The filesystem preserves explicit timestamps, including the Unix epoch. Reading metadata does not rewrite old files.

WFS2 stores a [random version 4 UUID](../internal/fs/identity.go) in the filesystem. Moving a stick or changing its label keeps the UUID. Reformatting creates a new one. A hardware path such as `/dev/disk/by-path/usb-2-3` identifies a socket in the disk manager. Short names such as `usb` and `usb2` reflect discovery order. Duplicate selectors are suppressed. See [choosing a stable path](machines.md#choose-a-stable-disk-path).

Local and SSH Zsh sessions can browse the same mounted filesystems as SFTP and the Go console. Use `df -hT` for space and filesystem types. Use `system disk` to see read-only status. After entering a UUID link, `/bin/pwd -P` shows the physical mount path and `df -hT .` reports its filesystem.

Open files and working directories in Zsh follow renames. Removal, replacement and remounting invalidate old handles. After reconnecting a disk, use `cd /` and enter the mount again.

### Access differences

| Task | Where to do it |
| --- | --- |
| Browse, copy or edit ordinary files | Zsh, SFTP or the Go console, subject to the [filesystem's capabilities](external-disks.md#what-can-be-changed) |
| Mount or unmount a disk, change a label or manage a volume | [Direct SSH commands](host-commands.md#direct-ssh-commands) or the Go console. The Zsh commands `system disk` and `system volume` report status |
| Transfer a named block volume | Use the [SSH volume streams](machines.md#back-up-and-restore-volumes). The `.volumes` directory shows names and sizes |
| Install public keys, stage updates or save guest settings | Use SFTP for `/.ssh/authorized_keys`, `/update` and root-level `NAME.vm` files. These paths stay hidden from Zsh even through a UUID. The host's private key and password record stay protected from both |
| Share storage with a guest | Use WFS2 for bind mounts and named volumes. For a whole external drive, unmount its filesystems before assigning the device to the guest |

## Utility compatibility

The selected [34 coreutils applets](../internal/hostboot/bundle.go) share a static executable. The Rust tools include separate builds of grep, sed, awk, tar, find and xargs. `ls -la`, `df -hT`, ordinary copies, pipes, redirection, `find` with `xargs` and compressed tar archives have integration tests. The kernel synthesizes a mount table for `df`.

- WFS2 has no general hard links, symbolic links, device creation, extended attributes or reflinks in this shell. Archive mode and metadata-preserving copies may warn or lose metadata. `stat -f` can show an unknown type.
- The tested tar snapshot rejects `-C`. Change directory before running it. For example, use `(cd /mnt/storage && tar -czf /backup.tgz notes)` when the source is a directory named `notes`.
- The larger coreutils release also exercises calls such as `syncfs`, `chroot`, priority changes and monotonic POSIX timers that Capybara does not fully implement. These affect tools such as `sync`, `nice` and `timeout`. An optional syscall probe returning an error can be harmless when the tool falls back.
- A six-command Go prototype had a smaller binary and faster launches than the equivalent Rust selection. In ARM64 QEMU with HVF, the pinned median for `ls -lah /docs` was 0.390 ms for Go and 0.564 ms for Rust across 21 measurements. The Rust build was chosen for upstream option coverage and the larger available command set. These measurements apply to the prototype, with no SSH round trip.

## Build

Follow the [Pi prerequisites](raspberry-pi.md#choose-and-build-a-card), including the Mola and Timmy checkouts for both launchers. The tool recipe also needs Bash, rustup with Rust 1.100.0, LLVM with Clang, `llvm-ar`, `llvm-ranlib` and `llvm-strip`, Git, curl, tar, `shasum` and LZ4. Set `LLVM_PREFIX` to the LLVM installation prefix if needed. The default is Homebrew's Apple Silicon prefix. The script uses the compiler bundled with the selected rustup toolchain and a local target sysroot.

```sh
HOST_TOOLS_FETCH=1 RUST_TOOLCHAIN=1.100.0 make host-tools
make pi-default HOST_TOOLS=build/host-tools/bin
```

For a PC, add `PLATFORM=pc` to `make host-tools`, and `PLATFORM=pc HOST_TOOLS=build/amd64/host-tools/bin` to `make pc`. The build says whether the image has Zsh.

If the stable toolchain is already Rust 1.100.0, omit `RUST_TOOLCHAIN`. The [build recipe](../tools/host-shell/build.sh) uses [pinned archives](../tools/host-shell/inputs.tsv), verifies SHA-256 and reads exact revisions from `../scratch/coreutils` and `../scratch/grep` when available. Set `HOST_TOOLS_SCRATCH` for another parent directory. With fetching enabled it can obtain missing revisions from the upstream repositories. Omit `HOST_TOOLS_FETCH` for offline rebuilds with populated `HOST_TOOLS_CACHE` and `CARGO_HOME`. Defaults are under `build/host-tools`.

The eight ARM64 executables, their upstream notices and the checksums are in `build/host-tools`. The packer checks each ELF, compresses the guest launcher and tools, and runs the boot decoder against the original bytes. Both the card image and the update include the additional notices in the boot partition's `notice.txt`. Use `build/pi/capybara-default.img` for a new card and `build/pi/capybara-default.update` for an existing installation. Keep specifying `HOST_TOOLS` for future builds that should include Zsh. Omitting it preserves the Go-only build. The base card stays independent of the guest and shell checkouts.

## Test

```sh
make test-host-shell HOST_TOOLS=build/host-tools/bin
make test-pi5 HOST_TOOLS=build/host-tools/bin PI5_QEMU=/path/to/qemu-system-aarch64 \
  PI_TESTS='TestBoardGuests|TestBoardTimmy|TestBoardHostLaunchers|TestBoardHostExternalFiles|TestBoardHostLargeDirectory|TestHostShellUSB'
```

The [Pi 5 emulator](raspberry-pi.md#run-and-test-without-a-board) needs user networking. The SSH test uses a disposable disk and a loopback port. It exercises both Backspace encodings, Ctrl-H and DEL. The USB test types `ls -la` at the first Zsh prompt, presses Backspace twice and compares the screen and cursor with the earlier `ls -` display. It retypes `la`, runs the command and checks `help`. A second boot injects a serial NUL and checks that no `^@` appears before the first prompt. The test compares the restored overview pixel for pixel after `exit` and Ctrl-D, then checks F2. The SSH test opens a separate `console@` session, resizes it and verifies that the first key reaches Zsh. `TestBoardHostLaunchers` exercises Debian, a test registry, pipes and guest exit status.

The USB test also removes a stick while the shell has files open, remounts it and checks for unintended writes. It verifies a staged update. `TestBoardHostExternalFiles` exercises exFAT, NTFS, ext4 and APFS on one USB drive, including duplicate labels, SFTP renames, read-only mounts and stale handles. `TestBoardHostLargeDirectory` checks every filename returned by Zsh and SFTP in an exFAT directory larger than the WFS2 file limit.

To test a complete upgrade, keep a previous working `.img` and `.update` together outside the output directory. Give their common path without the extension. The harness works on a copy and waits through the trial period.

```sh
make test-pi5 HOST_TOOLS=build/host-tools/bin PI5_QEMU=/path/to/qemu-system-aarch64 \
  PI_PREVIOUS="$PWD/previous/capybara-default" PI_TESTS=TestHostShellUpdate
```
