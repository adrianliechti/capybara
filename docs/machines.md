# Run and manage virtual machines

Capybara runs up to 12 processes side by side. Most are Linux guests under [Roomette](https://github.com/adrianliechti/roomette). They are described by files, keep their data on volumes and can be managed over the network.

**Run trusted guests only.** The shadow MMU and Roomette's generated code are not hardened against a hostile guest.

## Prepare the disk

The first 8 MiB of a disk hold the shell's files. Volumes for guests and files over 64 KiB share the space from 9 MiB on. `make run` creates a disk of 64 GiB, whose file only takes the space that is used. A disk of 8 MiB is enough for files alone. With Capybara off, make it larger with `go run ./cmd/disk grow data.img 65536`, then type `volume format` in Capybara.

```text
volume                      list volumes and free space
volume create web 8192      a disk of 8 GiB, which takes space as it fills
volume clone web test       another disk with the same contents, at once
volume rm web               refused while a guest uses it
```

Each volume also takes 1 MiB for every 256 GiB of its size, to keep track of its space.

`disk` lists the drives of the machine, and `disk format NAME` makes one of them Capybara's. If it is not empty, the command shows what is on it and asks for another word, `erase`. A Raspberry Pi can also have [USB disks](raspberry-pi.md#use-usb-disks), whose volumes are called `usb:NAME`. `disk test` measures the speed of the main disk with a temporary volume.

With Capybara off, `go run ./cmd/disk` copies volumes from and to files.

```sh
go run ./cmd/disk volumes data.img
go run ./cmd/disk import-image data.img debian build/debian.elf
go run ./cmd/disk export data.img web web.raw
```

## Clone a volume

`volume clone web test` makes a second volume with the contents of the first. It takes a moment, whatever the size, because no data is copied. Both are ordinary volumes from then on: a guest can write to either of them without the other noticing, both can be cloned again, and either can go first. A snapshot is a clone that nobody writes to.

**A guest can go on while its volume is cloned.** Its requests to the disk wait for that moment. The clone has what the disk had at this moment: all that the guest flushed, as after a loss of power. What Linux still kept in its memory is missing, so type `sync` in the guest first if it matters. The volumes of a guest with several disks are cloned one after another, not at one moment.

Two volumes share what they have in common, in parts of 1 MiB. The first write to a shared part copies it, which costs a guest up to 2 MiB of disk transfers more for that write. Later writes to it are as fast as before.

```text
disk   web  8192 MiB, 1200 used, 1160 of it shared
disk   test  8192 MiB, 1170 used, 1160 of it shared
free   14000 of 16375 MiB
```

`used` is what a volume holds, and `shared` the part that others hold as well. That part takes space only once. Removing a volume frees what it does not share, and so does a guest that discards data.

**A clone can fill the disk later.** The guest's old data stays for the clone, so a guest needs new space even to change what it already has. When there is none, Linux gets an I/O error for that write. Nothing else is lost: what was there before stays readable, and the clone does not change. Remove a volume to make space, then restart the guest, since Linux may have made its file system read-only.

To go back to a clone, stop the guest and put another clone in the place of its volume:

```text
kill 1
volume rm web
volume clone test web
start web
```

## Describe a guest

A guest is a file `NAME.vm` with words of the form `key=value`.

```text
write web.vm image=debian disk=web memory=512 forward=8080:80 autostart=on restart=on
start web
```

| Key | Meaning |
| --- | --- |
| `image` | Volume with the program that starts the guest. Without it, the one that QEMU's loader supplied |
| `guest` | `roomette` or `debian`, for a program that QEMU's loader supplied |
| `memory` | MiB for Linux, 256 by default. The process may use 512 MiB more for itself |
| `cpus` | Virtual CPUs that Linux sees, 1 by default. The guest gets as many real CPUs, up to those that the machine has |
| `disk` | Volume for the guest, up to four times. Debian needs 4 GiB or more for the first, puts its data there and keeps changes across restarts. `usb:NAME` is a volume on a USB disk. `usb`, `usb2` and so on is a [whole USB disk](raspberry-pi.md#use-usb-disks) with everything on it |
| `forward` | `PORT:GUESTPORT`, a TCP port of Capybara that leads to the guest, up to eight times |
| `network` | `own` gives the guest [its own address](#give-a-guest-its-own-address), `shared` is the default |
| `address` | `IP/BITS,GATEWAY`, a fixed address of its own |
| `autostart` | `on` starts the guest with the machine |
| `restart` | `on` starts the guest again after an error |

`ps` lists processes and the addresses of their own, `attach ID` opens a console, `log NAME` shows the last 16 KiB of output, and `kill ID` ends a guest at once, like a power loss. `attach` and `kill` also take the name. On a console, Ctrl-T returns to the shell and leaves the guest running. Ctrl-] stops it.

## After an error

With `restart=on`, a guest starts again if its Linux panics or halts, if Roomette fails, or if Capybara ends it because it used too much memory. The first time this takes a second, then two, four and so on, up to a minute. After ten minutes without an error it is a second again. `ps` shows how often this happened and why, and the guests that are about to start. Their `log` goes on.

`poweroff` in the guest, `kill`, `capy stop` and Ctrl-] keep it off. `kill NAME` also stops one that is about to start. `reboot` in the guest always starts it again, whatever `restart` says. In the BusyBox guest that is `reboot -f`, and `poweroff -f` ends it.

If Capybara itself crashes, it shows the message, resets the machine after 5 seconds and starts again. The file `crash.log` has the message and the last lines of the console, the newest crash first, up to 32 KiB. **Read it before you pass it on.** Whatever was on the console is in it, also the address that `api` prints, with its token. On a Raspberry Pi and some PCs [a watchdog](kernel.md#recovery) does the same if the system hangs. After three crashes within a few minutes, guests do not start by themselves until the next `reboot`, and the shell and `ps` say so.

To read a message on the screen instead, type `touch crash.stop`. As long as this file exists, a crash stops the machine for good, a hang too, and there is no watchdog. `rm crash.stop` ends this. The file counts from the moment the disk is mounted.

## Give a guest its own address

With `network=own`, a guest is a computer of its own in your network, like a virtual machine with a bridged port. All its TCP and UDP ports are reachable at its address without `forward`, and two guests can use the same port.

```text
write web.vm image=debian disk=web network=own
start web
net
```

The router gives the address by DHCP and learns the guest's name. `net` shows the address and the MAC of each guest, and `ps` and `capy guests` show the address. The MAC comes from the machine's MAC and the guest's name. It stays the same, so a router can always give the guest the same address. Two guests with one name cannot run with their own addresses at the same time. When a guest ends, Capybara returns its address to the router.

To choose the address yourself, write `address=192.168.1.50/24,192.168.1.1` in place of `network=own`. Take one that the router does not give to others. Capybara first asks the network if somebody has it. In that case `net` shows the MAC of the other device, and Capybara asks again every 10 seconds.

- A guest uses only its own address. It cannot send as another guest or as Capybara, and does not get their traffic. The management service stays at Capybara's address.
- `forward=8080:80` also works at the guest's own address. Port 8080 then leads to port 80, and port 80 is still there.
- Linux itself still has the address `192.168.127.2`, because Capybara passes on the contents of connections, not packets. Services in the guest see all clients as `192.168.127.1`. Broadcasts, multicast (as for mDNS) and IPv6 do not reach the guest, and Capybara answers a ping for it.
- A guest cannot reach itself at its own address. Use `localhost` there.
- Others can have 63 connections to a guest at once, and use 32 of its UDP ports. The guest's own connections come on top, up to 125 sockets in all.

**Some networks allow only one MAC for each port**: Wi-Fi bridges, switches with port security, and many cloud and company networks. The guest then gets no address, or one that nobody reaches. Use `forward` with Capybara's address there.

## Set the clock

A machine starts with the time of its own clock. Once the network has an address, Capybara asks a time server and corrects the time, then again every 17 minutes. After a failure it tries again after 15 seconds, and then less and less often. Programs and guests that run already get the new time within about a second. Only the time of day changes: timers, waits and Linux's uptime go on as before.

```text
date                               show the time in UTC and its source
date sync                          ask the server now
write time.server 192.168.1.1      use this server, by name or address
write time.server off              ask nobody
```

The file `time.server` takes effect with the next request, so type `date sync` after a change. A port can follow the server, as in `ntp.example:1123`. Without the file, Capybara asks the server that the router offers by DHCP (option 42). If there is none, or it does not answer, it asks `time.cloudflare.com`.

The answers are not signed, so whoever controls the network controls the time. A time from before the kernel was built is refused.

## Manage from another computer

`api on` starts the management service, also after each reboot. `api` prints its address, which includes the access token and the hash of the server's key. **Treat this address like a password.** In QEMU, forward the port first and use `127.0.0.1` in the address.

```sh
API_PORT=8443 FORWARD=8080 make run
task build:capy # in another terminal
export CAPYBARA='https://127.0.0.1:8443#TOKEN.HASH'
build/capy image debian build/debian.elf
build/capy run volume create web 8192
build/capy run write web.vm image=debian disk=web forward=8080:80
build/capy start web
build/capy console web
build/capy console
```

`console` without a name opens Capybara's shell. It edits lines like the local one, and `exit` or Ctrl-D leaves it. `roomette`, `debian` and `attach ID` open the console of a guest, and Ctrl-T returns to the shell. `wget` shows a page but saves no file there.

`import NAME FILE` copies a raw disk to a new volume, and `export NAME FILE` copies a volume back while no guest uses it. Both check that the copy is complete. For a backup of a guest that runs, export a clone:

```sh
build/capy run volume clone web backup
build/capy export backup web.raw
build/capy run volume rm backup
```

`guests`, `stop`, `logs` and `run` complete the list. `make guest-debian` builds `build/debian.elf`.

`update` replaces [Capybara itself](#update-capybara).

The service is an ordinary process. It speaks TLS 1.3 and answers only requests with the token. `capy` checks the server's key before it sends the token. Whoever has the token controls the whole machine. To replace the token and key, type `api off`, remove `api.token`, `api.key` and `api.pin`, and type `api on`.

| Request | Effect |
| --- | --- |
| `GET /v1/guests` | List processes |
| `POST /v1/guests/NAME/start`, `/stop` | Start or end a guest |
| `GET /v1/guests/NAME/console?from=N` | Output from byte N on, waits up to 15 s. The header `Next` has the next N. `id=ID` tells guests of one name apart |
| `POST /v1/guests/NAME/console` | Type the body |
| `PUT /v1/images/NAME` | Store a guest image of up to 288 MiB |
| `PUT /v1/volumes/NAME` | Store a gzip-compressed disk, whose size is in the header `Volume-Size` |
| `GET /v1/volumes/NAME` | Return a volume in the same form |
| `GET /v1/update` | The versions of Capybara, and whether one was taken back |
| `PUT /v1/update` | Store another version and restart with it |
| `POST /v1/update/switch` | Restart with the version that does not run |
| `POST /v1/command` | Run a line in the shell |

## Update Capybara

A Raspberry Pi and a PC that starts from its own drive have room for two versions of Capybara. An update replaces the one that does not run. If the new version does not work, the machine goes back to the old one by itself, so nobody has to be there.

```sh
make pi-debian                                   # or: make PLATFORM=pc pc
build/capy update build/pi/capybara-debian.update
```

`capy` waits, and says how it ended:

```text
Sending version 2026-12-24-1a2b3c4d5, 73 MiB.
The machine starts again with version 2026-12-24-1a2b3c4d5.
Version 2026-12-24-1a2b3c4d5 runs. It stays if it works for a minute.
Version 2026-12-24-1a2b3c4d5 works and stays.
```

- The machine checks the whole update on its disk before it starts from it. One for another kind of machine, or a damaged one, changes nothing.
- A new version starts once. It stays after it has worked for a minute, with its files, and with the network and the management service if that is on. After a crash, a hang, a loss of power or a restart before that, the old version starts again. It also does if the new one does not work within five minutes.
- `capy update` and the shell's `update` show both versions, and which one was taken back last and why.
- `capy update switch`, or `update switch` in the shell, goes back by hand. The other version has to work for a minute too.
- Files, volumes and guests stay as they are. **A version that changes the format of the disk cannot be taken back**, because the old one does not read it. Its notes have to say so.
- The guests end when the machine restarts, like after a loss of power. Those with `autostart=on` start again.
- An update has no signature, since whoever has the token controls the machine anyway.
- On QEMU's `virt` and `microvm`, and on a PC that starts from a USB stick, there is nothing to update. Start the new kernel instead.

The version is the date and name of the commit, with `-changed` if files differ from it. `make VERSION=NAME` sets another one.

If neither version starts, connect the card or drive to a computer. This puts a version there and keeps files and volumes. **Check the name of the device first**, since the command writes to it:

```sh
go build -o build/disk ./cmd/disk
sudo build/disk update /dev/DEVICE build/pi/capybara-debian.update
```

## Run on a PC

`make PLATFORM=pc run` starts an emulated PC with UEFI, an NVMe drive and an Intel 82574L. **This has only run in QEMU, never on a physical PC.** For a first attempt on hardware, build with `make PLATFORM=pc all` and copy `build/amd64/efi/EFI` to a USB stick with FAT32.

A PC that starts by itself, and takes [updates](#update-capybara), needs `build/amd64/capybara-pc.img` from `make PLATFORM=pc pc` on its NVMe drive. Write it there from another system, for example with `dd`. **This erases the drive.** The first start turns the rest of it into space for volumes.

- The PC needs UEFI without Secure Boot and at least 2 GiB of RAM. The memory from 1 GiB to 1 GiB + 32 MiB must be free.
- Storage is the first NVMe drive, with sectors of 512 bytes. It must hold the image above, or one that `cmd/disk create` made. Capybara leaves an unknown drive alone. `disk format nvme` prepares an empty one for the next start, and `disk format nvme erase` one that has data, **which is lost**.
- The only supported network controller is the 82574L. Capybara gets its address by DHCP.
- The shell needs a serial port (COM1). There is no screen or USB keyboard support on a PC.
