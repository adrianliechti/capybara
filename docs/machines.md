# Run and manage virtual machines

Capybara is the host. It can run up to 12 processes side by side. The default boot image includes two launchers that use [Roomette](https://github.com/adrianliechti/roomette). `mola` starts a Debian guest. `timmy run` gives one container its own Linux guest. Neither starts a workload on a fresh machine. `capy guests` lists running, waiting and saved instances. The host's `ps` also shows services such as `api`.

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
go run ./cmd/disk import-image data.img mola build/mola.elf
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

To keep a guest configuration, write a file `NAME.vm` with words of the form `key=value`. Only guests saved with `autostart=on` start at boot.

```text
write web.vm guest=mola disk=web memory=512 forward=8080:80 autostart=on restart=on
start web
```

The default image has Mola and Timmy, so no guest needs an `image`. With the base image, add one with `capy image` or `import-image` and name it, as in `image=mola`.

| Key | Meaning |
| --- | --- |
| `image` | Volume with the program that starts the guest. Without it, the one that QEMU's loader supplied |
| `guest` | `mola` for Debian, `timmy` for [a container](#run-a-container), or `native` to [run a static application directly](native.md) |
| `run` | The container image for Timmy, such as `nginx` or `ghcr.io/owner/name:tag`. `guest=timmy` goes without saying |
| `files` | Private filesystem for a native application. Use an empty volume of 8 to 4096 MiB on the main disk to keep changes. Without this key the filesystem is temporary |
| `arg` | One argument after the program name, up to 32 in order, for `guest=native`. For a container they take the place of the image's command |
| `env` | One `NAME=value` environment variable, up to 32, for `guest=native` and containers. Settings are stored in plain text |
| `memory` | MiB for Linux, 256 by default. The process may use 512 MiB more for itself |
| `cpus` | Virtual CPUs that Linux sees, 1 by default. The guest gets as many real CPUs, up to those that the machine has |
| `disk` | Volume for the guest, up to four times, or once for a container. The first needs 4 GiB or more. An empty one gets a file system, and then keeps changes across restarts. Without a volume they are gone when the guest ends. `usb:NAME` is a volume on a USB disk. `usb`, `usb2` and so on is a [whole USB disk](raspberry-pi.md#use-usb-disks) with everything on it |
| `mount` | A named volume for Timmy, such as `pgdata:/var/lib/postgresql` or `usb:assets:/srv:ro`. Create it first. A guest can use up to four disks and mounts in total |
| `forward` | `PORT:GUESTPORT`, a TCP port of Capybara that leads to the guest, up to eight times |
| `network` | `own` gives the guest [its own address](#give-a-guest-its-own-address), `shared` is the default |
| `address` | `IP/BITS,GATEWAY`, a fixed address of its own |
| `autostart` | `on` starts the guest with the machine |
| `restart` | `on` starts the guest again after an error |

`ps` lists processes and the addresses of their own, `attach ID` opens a console, `log NAME` shows the last 16 KiB of output, and `kill ID` ends a guest at once, like a power loss. `attach` and `kill` also take the name. On a console, Ctrl-T returns to the shell and leaves the guest running. Ctrl-] stops it.

## Run a container

At the local prompt or in `capy console`, type `timmy` for help. Each `timmy run` pulls a public image from Docker Hub or another registry and starts it in a fresh guest. The boot image supplies the launcher and its Linux runtime. No container image is selected ahead of time.

```text
timmy run -it alpine
timmy run --rm python:alpine python3 -V
timmy run -d --name web -p 8080:80 nginx
```

The first command opens a shell. Type `exit` to return. The second runs one command. The third stays in the background and publishes TCP port 80 on port 8080 of the host. Try `log web` and `attach web`. Ctrl-T detaches. Each instance goes away when its program ends, including when you omit `--rm`. The command writes no `.vm` file.

| Option | Meaning |
| --- | --- |
| `-i`, `-t` | Keep input open and allocate a terminal. Combine as `-it` for a shell |
| `-d`, `--detach` | Start in the background |
| `--name NAME` | Set the name and hostname. Otherwise Timmy chooses a name |
| `-e NAME=VALUE`, `--env` | Set an environment variable. Repeat for more |
| `-p HOST:PORT`, `--publish` | Publish a TCP port. Only requested ports are forwarded |
| `-v NAME:/path`, `--volume` | Keep a directory in a named volume. Append `:ro` for read-only access or `:nocopy` to skip the initial copy |
| `--mount SPEC` | Use `type=volume,src=NAME,dst=/path`. The optional flags are `readonly` and `volume-nocopy` |
| `-m SIZE`, `--memory` | Memory for Linux, including the unpacked image. Default 1 GiB. Use MiB or a suffix like `768m` or `2g` |
| `--cpus N` | Virtual CPUs, 1 by default |

Options go before the image. Arguments after it replace the image's command and retain its entrypoint. Use quotes or a backslash to keep a space in a value. The Capybara shell does no variable expansion. For example, `timmy run --rm -e 'COLOR=sea green' alpine sh -c 'echo "$COLOR"'` runs the expansion in the container. Roomette can translate an image for the other CPU, which takes longer.

### Keep a database on a named volume

For [the official PostgreSQL image](https://hub.docker.com/_/postgres), the first start of a new database needs a password. Substitute your own value below. **The console echoes the command, including the password.** Port 5432 is published on the host, so omit `-p` if other machines should have no access.

```text
timmy run -it --name db -v pgdata:/var/lib/postgresql -p 5432:5432 -e POSTGRES_PASSWORD=REPLACE_ME postgres:19
```

Wait for PostgreSQL to finish initialization. Ctrl-C shuts it down cleanly. The next container can reuse the same database and password, even after a host reboot.

```text
timmy run -it --name db -v pgdata:/var/lib/postgresql -p 5432:5432 postgres:19
```

Pin the major version when reusing database files. PostgreSQL 18 and later use `/var/lib/postgresql`. For 17 and earlier use `/var/lib/postgresql/data`. On a 1 GiB host, `-m 768m` and the smaller `postgres:19-alpine` image worked in a fresh ARM64 VM.

A new `-v` name creates a thinly provisioned 4096 MiB Capybara volume. To choose a size, make it first. Use `usb:pgdata` in place of `pgdata` for a volume on the first prepared USB disk.

```text
timmy volume create pgdata 8192
timmy volume ls
```

A named volume starts with the image's files at the mount point, unless you specify `:nocopy`. It keeps subsequent changes independently of the image. Up to four volumes can be mounted at once. One guest at a time can use each volume. Capybara's `volume` command can list, clone and remove them. `timmy volume rm pgdata` deletes the data. Back it up first. Host directories and whole devices cannot be used with `-v`.

### Save a container configuration

Use `mount=` to name a volume that already exists. For example, after initializing the database above, this saves the launch settings without saving the password or starting it at boot.

```text
write db.vm run=postgres:19 memory=1024 mount=pgdata:/var/lib/postgresql forward=5432:5432
start db
```

For a persistent **whole container** that can start offline, put its root filesystem on a dedicated `disk=` volume. The first start downloads the image. Future starts keep all the changes and reuse that image. For a new image, use a new root disk. Named data volumes are independent and can be attached again.

```text
volume create web 8192
write web.vm run=nginx disk=web forward=8080:80 autostart=on restart=on
start web
log web
```

The settings in a `.vm` file use plain `key=value` words. Without `disk=` the container root is temporary, so the image must fit in the guest's memory and is downloaded again at every start. Timmy on Capybara supports public registries. It has no registry login, Docker API or Compose service.

## After an error

With `restart=on`, a guest starts again if its Linux panics or halts, if Roomette fails, or if Capybara ends it because it used too much memory. The first time this takes a second, then two, four and so on, up to a minute. After ten minutes without an error it is a second again. `ps` shows how often this happened and why, and the guests that are about to start. Their `log` goes on.

`poweroff` in the guest, `kill`, `capy stop` and Ctrl-] keep it off. `kill NAME` also stops one that is about to start. `reboot` in the guest always starts it again, whatever `restart` says. A container ends with its program, and an exit status other than 0 counts as an error.

If Capybara itself crashes, it shows the message, resets the machine after 5 seconds and starts again. The file `crash.log` has the message and the last lines of the console, the newest crash first, up to 32 KiB. **Read it before you pass it on.** Whatever was on the console is in it, but never the password, which the console does not show. On a Raspberry Pi and some PCs [a watchdog](kernel.md#recovery) does the same if the system hangs. After three crashes within a few minutes, guests do not start by themselves until the next `reboot`, and the shell and `ps` say so.

To read a message on the screen instead, type `touch crash.stop`. As long as this file exists, a crash stops the machine for good, a hang too, and there is no watchdog. `rm crash.stop` ends this. The file counts from the moment the disk is mounted.

## Give a guest its own address

With `network=own`, a guest is a computer of its own in your network, like a virtual machine with a bridged port. All its TCP and UDP ports are reachable at its address without `forward`, and two guests can use the same port.

```text
write web.vm guest=mola disk=web network=own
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

Capybara has a [web interface](#use-the-web-interface) and serves `capy`, a program for the command line. Both need the password of the machine.

### Choose the password

A machine asks for its password at the first start:

```text
Welcome to Capybara OS. This machine has no password yet. Choose one, and you
can manage the machine from a browser or from another computer.

Which keyboard is this?
  1  US
  2  UK
  3  German
  4  Swiss
Its number, or Enter for US: 4
The USB keyboard has the layout Swiss.

New password, or Enter to do this later: *************
The same once more: *************
The password is set. The command password changes it.

In a browser:    https://192.168.1.20:8443
On a computer:   capy login 192.168.1.20
Both ask for the password of this machine. Before you type it, compare the
SHA-256 fingerprint of the certificate:
16:DB:17:2B:B8:F5:6D:E0:4D:07:77:5D:AD:17:9B:76:
57:5B:B7:9C:E2:CE:72:99:45:4C:4C:5D:93:F4:FB:5F
```

- The question about the keyboard comes only if there is a USB keyboard, also if you connect it later. Without the right layout, the keys would give another password here than in your browser. `keyboard ch` changes the layout, with `us`, `uk`, `de` or `ch`.
- The password has 8 characters or more. It stays on the disk, but only as a salted hash (PBKDF2 with 600,000 rounds of HMAC-SHA-256), from which nobody can read it.
- With Enter you get to the shell without a password. Nobody can manage the machine over the network then, and it asks again at the next start. Guests with `autostart=on` do not wait for the answer.
- `password` in the shell changes it and ends all sessions. **This is also the way back if you forgot it.** The console of the machine itself asks for no password, so whoever is at its keyboard or serial line controls it.
- A machine without a disk does not ask, because it could not keep the password.

`api` shows the address and the fingerprint again. `api off` ends the management service and `api on` starts it, also after each reboot.

### Use the command line

`capy login` asks for the password once and keeps a session, not the password. In QEMU, forward the port first and use `127.0.0.1` as the address.

```sh
API_PORT=8443 FORWARD=8080 make run
task build:capy # in another terminal
build/capy login 127.0.0.1
build/capy run volume create web 8192
build/capy run write web.vm guest=mola disk=web forward=8080:80
build/capy start web
build/capy console web
build/capy console
```

`console` without a name opens Capybara's shell. It edits lines like the local one, and `exit` or Ctrl-D leaves it. `mola`, `timmy run -it IMAGE` and `attach ID` open a guest console. Ctrl-T returns to the shell. `capy run timmy run -d --name web -p 8080:80 nginx` starts a container directly from the managing computer. `wget` shows a page but saves no file there.

`import NAME FILE` copies a raw disk to a new volume, and `export NAME FILE` copies a volume back while no guest uses it. Both check that the copy is complete. For a backup of a guest that runs, export a clone:

```sh
build/capy run volume clone web backup
build/capy export backup web.raw
build/capy run volume rm backup
```

`guests`, `stop`, `logs`, `run` and `web` complete the list. `image NAME FILE` stores a program that starts guests, for `image=NAME`. `make guest-mola` and `make guest-timmy` build `build/mola.elf` and `build/timmy.elf`.

`update` replaces [Capybara itself](#update-capybara).

The first login shows the fingerprint of the machine's certificate. Compare it with the one that `api` shows on the machine, and type `yes` if it is the same. From then on `capy` talks only to the machine with this certificate, and checks that before it sends anything. In a script, give the fingerprint as well: `capy login 192.168.1.20 16:DB:17:...`, with the password in the variable `CAPYBARA_PASSWORD`.

A session ends after 12 hours, when the machine starts again, with `capy logout` and with a new password. Then `capy` asks for the password again. Before `capy update` it always does, because it has to log in again after the restart. With several machines, commands go to the one of the last login, or to the one whose address is in `CAPYBARA`. The certificates and sessions are in `capybara/machines.json`, in the folder of your user account for settings, and only you can read the file.

The service is an ordinary process. It speaks TLS 1.3 and answers only requests with a session, except for the login and the empty pages of the web interface. Whoever has the password controls the whole machine. After ten wrong passwords from one address, that address can try one more every five seconds. To replace the key and certificate, type `api off`, remove `api.key`, `api.cert` and `api.print`, and type `api on`.

### Use the web interface

Open `https://ADDRESS:8443` in a browser on a computer or phone, with the address that `api` prints, and log in with the [password](#choose-the-password) of the machine.

- **Guests** shows what runs and creates a guest with its disk in one step. Each guest is also in the side bar, with its state, and has a page with its console and its settings, which are the file `NAME.vm`.
- **Volumes** creates, clones, deletes, uploads and downloads. A download of a volume in use is a copy as of now, for which the page takes a clone and removes it again. An upload can be a raw disk, a file `.raw.gz` from such a download, or an image that starts guests, such as `mola.elf`.
- **Machine** shows the hardware, disks, network, time, the crash log and the versions of Capybara. It can reboot, power off and go to the other version. Only `capy update` installs a new one.

The menu at the bottom of the side bar has the light and dark appearance and the way out. This device remembers the appearance and the width of the side bar, and nothing else.

**The browser warns you the first time**, because nobody but the machine itself vouches for its certificate. Chrome says "Your connection is not private", and other browsers use similar words. Compare the certificate before you go on:

1. Type `api` on the machine, or `capy web` on a computer that has logged in before. Both show the SHA-256 fingerprint of the certificate.
2. Have the browser show the certificate. In Chrome, click "Not secure" beside the address and then the certificate's details. Firefox has "View Certificate" behind "Advanced". Safari shows it behind "Show Details". The exact words change with the versions.
3. Compare the SHA-256 fingerprint of the certificate, not the one of the public key that Chrome shows below. Some browsers write it in small letters and without colons.
4. If all of it is the same, go on past the warning and log in. **If it differs, do not enter the password**: something between you and the machine could read it.

The browser remembers your decision, some of them only for a few days. The certificate stays the same across reboots, so a new warning with another fingerprint means another machine, or that somebody removed `api.cert`.

The page does not keep the password. It gets a session, which ends when you log out or close the window, after an hour without a request, after 12 hours, and when the service starts again. Up to 16 sessions can be open, and another one ends the one that was idle for the longest time. If you let the browser store the password, its store protects the machine. The session of a page cannot use Capybara's shell or install another version, but it can do all that the pages offer.

By name, the page only opens under one of your own network: one without a dot, or one that ends in `.local`, `.lan`, `.home`, `.home.arpa`, `.internal` or `.localdomain`. Otherwise the owner of a public name could make it lead to your machine. An IP address always works.

**The console** is a terminal with 80 columns and 24 rows, which is what Linux in a guest expects. "Fit to window" makes it as large as the window and types `stty` with the new size, so use it at the prompt of a shell. "Keys" shows the keys that a phone lacks, or that a browser keeps for itself, such as Ctrl-W. Shift-Tab leaves the terminal. `export TERM=xterm-256color` gives programs their colors. If a guest writes faster than the network carries it, output between is missing.

"Stop" is like pulling the plug. To shut a guest down in order, type `poweroff` in its console. A container ends with its program.

### Requests

The pages use the same requests as `capy` and as your own programs. Start a session with `POST /v1/session` and the body `{"password": "...", "program": true}`, and send the header `Authorization: Session ID` with its number from then on. Errors are a sentence of text with a status from 400 on.

| Request | Effect |
| --- | --- |
| `GET /v1/guests` | List what runs, what is about to start again, and what has a file `NAME.vm`, with the settings |
| `POST /v1/guests` | Create a guest: `name`, `settings`, `start`, and for a new disk `new_disk` with a `name` and `size_mib`, or `from` to clone |
| `PUT /v1/guests/NAME`, `DELETE` | Change the settings, or delete them but not the disks |
| `GET /v1/guests/NAME/log` | The last output, also of a guest that ended |
| `POST /v1/guests/NAME/start`, `/stop` | Start or end a guest |
| `GET /v1/guests/NAME/console?from=N` | Output from byte N on, waits up to 15 s. The header `Next` has the next N. `id=ID` tells guests of one name apart |
| `POST /v1/guests/NAME/console` | Type the body |
| `PUT /v1/images/NAME` | Store a guest image of up to 288 MiB |
| `GET /v1/volumes` | List the volumes of all disks with their sizes, and the guests that need them |
| `POST /v1/volumes` | Create a volume: `name`, and `size_mib` or `from` to clone |
| `PUT /v1/volumes/NAME` | Store a raw disk, or one with `Content-Encoding: gzip`, whose size is in the header `Volume-Size` |
| `GET /v1/volumes/NAME`, `DELETE` | Return a volume compressed with gzip, or delete it |
| `POST /v1/downloads`, `GET` | Get an address that returns a volume once and without a session, as a link needs it, or the state of these downloads |
| `GET /v1/machine` | Describe the machine |
| `GET /v1/machine/crash-log`, `DELETE` | Read or delete the crash log |
| `POST /v1/machine/reboot`, `/poweroff` | End everything at once |
| `GET /v1/update` | The versions of Capybara, and whether one was taken back |
| `PUT /v1/update` | Store another version and restart with it, only for programs |
| `POST /v1/update/switch` | Restart with the version that does not run |
| `POST /v1/session`, `DELETE` | Start a session with `password`, or end it. Without `program`, it is one for a page, which cannot do everything and ends after an hour without a request |
| `POST /v1/command` | Run a line in the shell, only for programs |

## Update Capybara

A Raspberry Pi and a PC that starts from its own drive have room for two versions of Capybara. An update replaces the one that does not run. If the new version does not work, the machine goes back to the old one by itself, so nobody has to be there.

```sh
make pi-default                                  # or: make PLATFORM=pc pc-default
build/capy update build/pi/capybara-default.update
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
- An update has no signature, since whoever has the password controls the machine anyway.
- On QEMU's `virt` and `microvm`, and on a PC that starts from a USB stick, there is nothing to update. Start the new kernel instead.

The version is the date and name of the commit, with `-changed` if files differ from it. `make VERSION=NAME` sets another one.

If neither version starts, connect the card or drive to a computer. This puts a version there and keeps files and volumes. **Check the name of the device first**, since the command writes to it:

```sh
go build -o build/disk ./cmd/disk
sudo build/disk update /dev/DEVICE build/pi/capybara-default.update
```

## Run on a PC

`make PLATFORM=pc run` starts an emulated PC with UEFI, an NVMe drive and an Intel 82574L. **This has only run in QEMU, never on a physical PC.** For a first attempt on hardware, build with `make PLATFORM=pc pc` and copy `build/amd64/efi-default/EFI` to a USB stick with FAT32.

A PC that starts by itself, and takes [updates](#update-capybara), needs `build/amd64/capybara-pc-default.img` from `make PLATFORM=pc pc`, or `capybara-pc-base.img` without guests, on its first NVMe drive, or on a SATA disk if there is none. Write it there from another system, for example with `dd`. **This erases the drive.** The first start turns the rest of it into space for volumes.

- The PC needs UEFI without Secure Boot and at least 2 GiB of RAM. The memory from 1 GiB to 1 GiB + 32 MiB must be free. The CPU needs pages of 1 GiB, which some small Atom and Celeron models from before 2016 do not have.
- The shell is on the screen, in the picture that the firmware has left there, and on the first serial port (COM1). It takes a USB keyboard, whose layout `keyboard` changes.
- The power button does the same as `poweroff` in QEMU. On a physical PC, the firmware may keep it for itself and switch off at once.
- A device that Capybara does not know stays alone. Without a disk or a network, the shell still starts and says what is missing.

| Part of the PC | Works in QEMU | Never run at all |
| --- | --- | --- |
| Screen | UEFI's picture with 32 bits for each dot | Other formats. The screen then stays dark |
| Disks | NVMe, SATA through AHCI | Disks that turn, SATA behind a controller in RAID mode |
| USB keyboards and disks | xHCI, the controller for USB 3 | Taking it over from the firmware, ports that an older chipset shares with USB 2 |
| Network | Intel 82574L, Intel 82576 | Intel 82579, I210, I211, I217, I218, I219, I225, I226, I350, 82583V. Realtek RTL8111 and RTL8168 |

The drivers for the network controllers in the last column follow what other systems do. The Intel I210, I211, I225, I226 and I350 are close to the 82576, and the I217 to I219 to the 82574L. The descriptors of the Realtek driver work with the RTL8139 in QEMU, but its other registers are different. There is no driver for Realtek's RTL8125 or for WiFi. The shell shows the number of a controller that it does not know. If there are several, Capybara takes the first with a cable.

### Disks of a PC

**The main disk is the first that belongs to Capybara:** NVMe, then SATA in the order of the connectors, then USB. Capybara leaves all others alone until you decide. `disk` shows them:

```text
nvme    244198 MiB, not in use
sata    476940 MiB, Samsung SSD 860, not Capybara's
```

`disk format sata` prepares an empty disk, and `disk format sata erase` one that has data, **which is lost**. The first disk that you prepare is the main one from the next start on. An image that `cmd/disk create` made also works.

A SATA disk that you prepare while there is a main disk is next to it, like [a USB disk](raspberry-pi.md#use-usb-disks): its files and volumes have `sata:` before their names, and it never takes the place of the main disk. A guest can also have all of a disk that Capybara has not prepared, with `disk=sata`. The next ones are `sata2` to `sata5`. A CD drive counts too, and the names change if you use other connectors.

- Disks need sectors of 512 bytes. Those with 4096 inside that show 512 are fine, which are most of the large ones.
- If a request fails, the shell shows it in the list of `disk`, with the sector. A disk that does not answer for 40 seconds is given up until the next start. The rest of the machine goes on.
- If the firmware's setup has the SATA controller in RAID or IDE mode, choose AHCI. Another system on the PC may not start any more after that.
