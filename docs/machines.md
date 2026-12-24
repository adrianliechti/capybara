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
write web.vm image=debian disk=web memory=512 forward=8080:80 autostart=on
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
| `network` | `own` gives the guest [its own address](#give-a-guest-its-own-address), `shared` is the default |
| `address` | `IP/BITS,GATEWAY`, a fixed address of its own |
| `autostart` | `on` starts the guest with the machine |

`ps` lists processes and the addresses of their own, `attach ID` opens a console, `log NAME` shows the last 16 KiB of output, and `kill ID` ends a guest at once, like a power loss. On a console, Ctrl-T returns to the shell and leaves the guest running. Ctrl-] stops it.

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
