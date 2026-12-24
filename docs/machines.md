# Run and manage virtual machines

Capybara runs up to 12 processes side by side. Most are Linux guests under [Roomette](https://github.com/adrianliechti/roomette). They are described by files, keep their data on volumes and can be managed over the network.

**Run trusted guests only.** The shadow MMU and Roomette's generated code are not hardened against a hostile guest.

## Prepare the disk

The first 8 MiB of a disk hold the shell's files. Volumes for guests and files over 64 KiB share the space from 17 MiB on. `make run` creates a disk of 64 GiB, whose file only takes the space that is used. A disk of 8 MiB is enough for files alone. With Capybara off, make it larger with `go run ./cmd/disk grow data.img 65536`, then type `volume format` in Capybara.

```text
volume                      list volumes and free space
volume create web 8192      a disk of 8 GiB, which takes space as it fills
volume rm web               refused while a guest uses it
```

`disk` shows the drive, and `disk test` measures its speed with a temporary volume.

With Capybara off, `go run ./cmd/disk` copies volumes from and to files.

```sh
go run ./cmd/disk volumes data.img
go run ./cmd/disk import-image data.img debian build/debian.elf
go run ./cmd/disk export data.img web web.raw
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
| `disk` | Volume for the guest, up to four times. Debian needs 4 GiB or more for the first, puts its data there and keeps changes across restarts |
| `forward` | `PORT:GUESTPORT`, a TCP port of Capybara that leads to the guest, up to eight times |
| `autostart` | `on` starts the guest with the machine |
| `restart` | `on` starts the guest again after an error |

`ps` lists processes, `attach ID` opens a console, `log NAME` shows the last 16 KiB of output, and `kill ID` ends a guest at once, like a power loss. `attach` and `kill` also take the name. On a console, Ctrl-T returns to the shell and leaves the guest running. Ctrl-] stops it.

## After an error

With `restart=on`, a guest starts again if its Linux panics or halts, if Roomette fails, or if Capybara ends it because it used too much memory. The first time this takes a second, then two, four and so on, up to a minute. After ten minutes without an error it is a second again. `ps` shows how often this happened and why, and the guests that are about to start. Their `log` goes on.

`poweroff` in the guest, `kill`, `capy stop` and Ctrl-] keep it off. `kill NAME` also stops one that is about to start. `reboot` in the guest always starts it again, whatever `restart` says. In the BusyBox guest that is `reboot -f`, and `poweroff -f` ends it.

If Capybara itself crashes, it shows the message, resets the machine after 5 seconds and starts again. The file `crash.log` has the message and the last lines of the console, the newest crash first, up to 32 KiB. **Read it before you pass it on.** Whatever was on the console is in it, also the address that `api` prints, with its token. On a Raspberry Pi and some PCs [a watchdog](kernel.md#recovery) does the same if the system hangs. After three crashes within a few minutes, guests do not start by themselves until the next `reboot`, and the shell and `ps` say so.

To read a message on the screen instead, type `touch crash.stop`. As long as this file exists, a crash stops the machine for good, a hang too, and there is no watchdog. `rm crash.stop` ends this. The file counts from the moment the disk is mounted.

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

`import NAME FILE` copies a raw disk to a new volume, and `export NAME FILE` copies a volume back while no guest uses it. Both check that the copy is complete. `guests`, `stop`, `logs` and `run` complete the list. `make guest-debian` builds `build/debian.elf`.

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
| `POST /v1/command` | Run a line in the shell |

## Run on a PC

`make PLATFORM=pc run` starts an emulated PC with UEFI, an NVMe drive and an Intel 82574L. **This has only run in QEMU, never on a physical PC.** For a first attempt on hardware, build with `make PLATFORM=pc all` and copy `build/amd64/efi/EFI` to a USB stick with FAT32.

- The PC needs UEFI without Secure Boot and at least 2 GiB of RAM. The memory from 1 GiB to 1 GiB + 32 MiB must be free.
- Storage is the first NVMe drive, with sectors of 512 bytes. It must hold an image that `cmd/disk create` made. Capybara leaves an unknown drive alone, unless you type `nvme format`, which erases it and makes it Capybara's disk from the next start on.
- The only supported network controller is the 82574L. Capybara gets its address by DHCP.
- The shell needs a serial port (COM1). There is no screen or USB keyboard support on a PC.
