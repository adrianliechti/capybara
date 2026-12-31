# Run and manage virtual machines

Capybara is the host. It can run up to 63 processes side by side, including services and forked children. The default boot image includes two launchers that use [Roomette](https://github.com/adrianliechti/roomette). `mola` starts a Debian guest. `timmy run` gives one container its own Linux guest. Neither starts a workload on a fresh machine. `guests` lists running, waiting and saved instances. The host's `ps` also shows services such as `sshd`.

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

### Choose a stable disk path

Capybara mounts the main filesystem at `/`. At the initial `capybara:/>` prompt, `write note hello` and `write /note hello` address the same file. Use `ls /` for the main disk, `ls /mnt` for secondary disks and `ls /mnt/by-uuid` for all available filesystem UUIDs, including the main disk's. `disk` shows devices, sizes, mount paths, UUIDs and USB ports. From your computer use `ssh root@192.168.1.20 'disk --json'` with your machine’s address.

Each console remembers its own working directory. If you rename that directory, one of its parents or its disk label in the same shell, the prompt follows the change. Use `pwd` to see the path, `cd ..` to move up and `cd` to return to `/`.

| What you want to identify | Example | When it changes |
| --- | --- | --- |
| The host's main filesystem | `/` | When you choose a different main disk |
| A secondary disk by name | `/mnt/archive` | When you change its label |
| The same filesystem across renames and cable moves | `/mnt/by-uuid/842422f2-6813-4f41-9ffb-d0297db0a305` | When reformatted or given a new UUID |
| Whatever is in a particular USB socket | `/dev/disk/by-path/usb-1-2.1` | When the controller, port or hub path changes |
| A temporary discovery slot | `usb`, `usb2`, `sata` | Can change at boot or when drives are reconnected |

As in [Linux persistent storage naming](https://docs.redhat.com/en/documentation/red_hat_enterprise_linux/10/html/managing_file_systems/overview-of-persistent-naming-attributes), a filesystem UUID identifies the data, and a path through the hardware identifies a location. Capybara mounts prepared WFS2 filesystems directly. The UUID and label paths access the same files. Use a USB device path in a whole-disk configuration or a disk command.

[External filesystems](external-disks.md) use these paths too. USB disks with exFAT, NTFS, ext4 and APFS need no formatting. Use `disk unmount usb` to release all their filesystems before giving the whole disk to a guest. The WFS2 label, UUID, bind and named volume commands below apply only to native disks.

**Upgrading from the `/mnt/main` layout** requires no disk changes. Update saved paths such as `/mnt/main/shop` to `/shop`. Capybara reserves `/mnt` for the mount table even when a disk is missing. If the main disk already contains a file or directory named `mnt`, access it through `/mnt/by-uuid/<uuid>/mnt` and use `mv` to give it another name.

**Check the model, size and port before formatting.** `disk format usb` prepares an empty USB disk. If it already holds data, the command reports that and stops. **Adding `erase` destroys the contents.** Leave a drive with existing partitions unformatted to [pass it through to Linux](raspberry-pi.md#use-usb-disks).

On a prepared secondary disk, `disk label usb archive` sets its name. To change it, specify a mount root such as `disk label /mnt/archive photos` or use the full UUID path. Without a label the name is `disk-` followed by the first eight UUID digits. Choose a unique label of 1–32 letters, digits, dots, dashes or underscores. `main` and `by-uuid` are reserved.

`disk --json` reports duplicate names in `mount_conflict` and duplicate UUIDs in `duplicate_uuid`. Each ambiguous path is unavailable until you resolve the conflict. If only the names collide, use the UUID path to rename one disk with `disk label /mnt/by-uuid/<uuid> backup`. If only the UUIDs collide, the distinct names still work.

A disk image copied byte for byte carries its UUID with it. With the copy offline, use `go run ./cmd/disk uuid copy.img new` to give it a new UUID and `go run ./cmd/disk label copy.img backup` to give it a distinct name.

```text
disk
ls /mnt/by-uuid
cd /mnt/archive
mkdir projects
write projects/hello hi
cd
cat /mnt/archive/projects/hello
volume create /mnt/archive/.volumes/data 8192
ls /mnt/archive/.volumes
```

Ordinary files live under the mount. `.volumes/NAME` selects a thin block volume for commands that take a volume. For example, `pgdata` always means `/.volumes/pgdata`, even after `cd`. Substitute the UUID path for `/mnt/archive` in a saved configuration to keep using a disk after a rename. `disk test` measures the main disk with a temporary volume.

Use `ls .volumes` at a disk root, `ls /mnt/archive/.volumes` or SFTP to see the disk and image names and their sizes in bytes. This directory is read-only. To create, clone or remove volumes, use `volume`. Use [volume import and export over SSH](#back-up-and-restore-volumes) to transfer the contents. If an older disk already contains an ordinary file or directory named `.volumes`, move it aside to see the volume list.

With Capybara off, `go run ./cmd/disk` copies volumes from and to files.

```sh
go run ./cmd/disk uuid data.img
go run ./cmd/disk volumes data.img
go run ./cmd/disk create-volume data.img scratch 1024
go run ./cmd/disk import-image data.img mola build/mola.elf
go run ./cmd/disk export data.img web web.raw
```

`create-volume` makes an empty disk volume of the given size in MiB. It allocates storage on first write and refuses to replace an existing volume.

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

To keep a guest configuration, write a file `/NAME.vm` with words of the form `key=value`. Guests start on demand by default. Use `autostart=on` for a background service or `console=on` for the guest that should have the local screen and keyboard at boot.

```text
write web.vm guest=mola disk=web memory=512 forward=8080:80 autostart=on restart=on
start web
```

The default image has Mola and Timmy, so no guest needs an `image`. With the base image, add one with [`image import`](#back-up-and-restore-volumes) or `import-image` and name it, as in `image=mola`.

| Key | Meaning |
| --- | --- |
| `image` | Volume with the program that starts the guest. Without it, the one that QEMU's loader supplied |
| `guest` | `mola` for Debian, `timmy` for [a container](#run-a-container), or `native` to [run a Linux executable directly](native.md) |
| `run` | The container image for Timmy, such as `nginx` or `ghcr.io/owner/name:tag`. `guest=timmy` goes without saying |
| `files` | Private filesystem for a native application. Use an empty volume of 8 MiB to 256 GiB on the main disk to keep changes. It holds up to 4096 files and directories. Without this key the filesystem is temporary |
| `grow` | `on` allows the native `files=` volume to grow at launch, up to 256 GiB. The calculation leaves 512 MiB free. The volume stays sparse and never shrinks. Defaults to `off` |
| `hypervisor` | `on` grants a trusted `guest=native` application access to [`/dev/kvm`](linux.md#the-kernel-interface) on ARM64 with EL2 and GICv3 or x86-64 with AMD SVM/NPT or Intel VMX/EPT. Defaults to `off` |
| `display` | `on` gives a `guest=native` application the screen, the keyboard and the mouse of the machine, see [Desktop](desktop.md#interfaces-of-the-kernel). Defaults to `off` |
| `arg` | One argument after the program name, up to 32 in order, for `guest=native`. For a container they take the place of the image's command |
| `env` | One `NAME=value` environment variable, up to 32, for `guest=native` and containers. Settings are stored in plain text |
| `memory` | MiB for Linux, 256 by default. The process may use 512 MiB more for itself |
| `cpus` | Virtual CPUs that Linux sees, 1 by default. The guest gets as many real CPUs, up to those that the machine has |
| `disk` | Volume for the guest, up to four times, or once for a container. The first needs 4 GiB or more. An empty one gets a file system, and then keeps changes across restarts. Without a volume they are gone when the guest ends. Use `/mnt/archive/.volumes/data` for another disk or a [whole USB device path](raspberry-pi.md#use-usb-disks) for passthrough |
| `mount` | A named volume or bind for Timmy, such as `pgdata:/var/lib/postgresql` or `/mnt/archive/assets:/srv:ro`. Create it first. A guest can use up to four disks and mounts in total |
| `forward` | `[IP:]HOST:GUEST` with optional `/tcp` or `/udp`. Repeat up to eight times |
| `network` | `own` gives the guest [its own address](#give-a-guest-its-own-address), `shared` is the default |
| `address` | `IP/BITS,GATEWAY`, a fixed address of its own |
| `autostart` | `on` starts a guest in the background at boot. Defaults to `off` |
| `console` | `on` starts the guest in the foreground after first-boot setup. The first valid `.vm` file with this option in alphabetical order wins. It takes precedence over `autostart`. Defaults to `off` |
| `restart` | `on` restarts after an error. `always` also restarts after a successful exit. Defaults to `off`. See [restart behavior](#after-an-error) |

`ps` lists processes and the addresses of their own, `attach ID` opens a console, `log NAME` shows the last 16 KiB of output, and `kill ID` ends a guest at once, like a power loss. `attach` and `kill` also take the name. On a console, Ctrl-T returns to the shell and leaves the guest running. Ctrl-] stops it.

## Run a container

At the local prompt or over SSH, type `timmy` for help. Each `timmy run` pulls an image from Docker Hub or another registry and starts it in a fresh guest. The boot image supplies the launcher and its Linux runtime. No container image is selected ahead of time.

```text
timmy run -it alpine
timmy run --rm python:alpine python3 -V
timmy run -d --name web -p 8080:80 nginx
```

The first command opens a shell. Type `exit` to return. The second runs one command. The third stays in the background and publishes TCP port 80 on port 8080 of the host. Try `log web`, `timmy exec -it web sh` or `attach web`. Ctrl-T detaches. Each instance goes away when its program ends, including when you omit `--rm`. The command writes no `.vm` file.

| Option | Meaning |
| --- | --- |
| `-i`, `-t` | Keep input open and allocate a terminal. Combine as `-it` for a shell |
| `-d`, `--detach` | Start in the background |
| `--name NAME` | Set the name and hostname. Otherwise Timmy chooses a name |
| `-e NAME=VALUE`, `--env` | Set an environment variable. Repeat for more |
| `-p [IP:]HOST:PORT`, `--publish` | Publish a TCP port, or append `/udp` for UDP |
| `-v NAME:/path`, `--volume` | Keep a directory in a named volume. Append `:ro` for read-only access or `:nocopy` to skip the initial copy |
| `-v ./dir:/path` | Share a directory or single file from the host. Append `:ro` to prevent writes |
| `--mount SPEC` | Use `type=volume,src=NAME,dst=/path` or `type=bind,src=./dir,dst=/path`. Add `readonly` to either or `volume-nocopy` for a named volume |
| `-m SIZE`, `--memory` | Memory for Linux, including the unpacked image. Default 1 GiB. Use MiB or a suffix like `768m` or `2g` |
| `--cpus N` | Virtual CPUs, 1 by default |

Options go before the image. Arguments after it replace the image's command and retain its entrypoint. Use quotes or a backslash to keep a space in a value. The Capybara shell does no variable expansion. For example, `timmy run --rm -e 'COLOR=sea green' alpine sh -c 'echo "$COLOR"'` runs the expansion in the container. Roomette can translate an image for the other CPU, which takes longer.

### Publish ports

`-p 8080:80` publishes TCP port 80 on port 8080 of every host interface. Use `-p 127.0.0.1:8080:80` for loopback only. Specify `-p 1053:53/udp -p 1053:53/tcp` for both protocols on the same number. The host reserves TCP port 22 for management. Use `timmy port web` to inspect the mappings for a running guest named `web`. Under QEMU the virtual host has a separate network. A connection from the computer running QEMU also needs a corresponding QEMU host forward.

For example, `FORWARD="8080 8081" UDP_FORWARD=1053 make run` connects the same ports on your computer's loopback interface to Capybara. On a physical machine publish only the ports you want other computers to reach. Use [SSH forwarding](#use-ssh-and-sftp) for a private TCP service.

### Share files with a container

On a WFS2 disk, use a bind mount for a project directory, configuration file or output you want to edit from Capybara or over SFTP. Source files and directories must already exist. Paths starting with `./` use the current directory. Use an absolute path such as `/shop/assets` on the main disk or `/mnt/archive/assets` on a secondary disk. A bind must select an existing file or directory below a disk root.

```text
mkdir site
write site/index.html Hello
timmy run -d --name site -p 8080:80 -v ./site:/usr/share/nginx/html:ro nginx
write site/index.html Updated
timmy exec site cat /usr/share/nginx/html/index.html
```

Timmy shares just that subtree over virtiofs. Changes are visible on both sides. Disk roots, management credentials and `.volumes` are excluded. The main disk also protects `/.ssh`, `/update` and `/NAME.vm` through both the root and its UUID alias. A read-only bind still sees updates made on the host. Use a [named volume](#keep-a-database-on-a-named-volume) when Linux ownership, links or other filesystem features matter.

### Sign in to a registry

`timmy login` uses Docker Hub by default. For another registry give its host and optional port. Enter the password or access token at the hidden prompt. `timmy compose login` and `timmy registry login` are aliases for the same host-wide registry session. Use `logout` with any of the three spellings to end it.

```text
timmy compose login -u alice ghcr.io
timmy run ghcr.io/alice/app:latest
timmy logout ghcr.io
```

Authenticated pulls require HTTPS. The Capybara kernel keeps up to 16 registry logins in host RAM. After the login command exits, a new bundled Timmy or Compose launcher asks the kernel for the matching credential. The login works from any session on that machine, even after disconnecting SSH. Logging out clears that registry. Rebooting clears all of them. A registry login is separate from the password for the machine. You can pipe a token from your computer over SSH without putting it in the command line.

```sh
printf '%s' "$REGISTRY_TOKEN" | ssh -T root@192.168.1.20 'timmy compose login -u alice --password-stdin ghcr.io'
```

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

A new `-v` name creates a thinly provisioned 4096 MiB Capybara volume. To choose a size, make it first. Use `/mnt/archive/.volumes/pgdata` in place of `pgdata` to put the data on a disk labeled `archive`.

```text
timmy volume create pgdata 8192
timmy volume ls
```

A named volume starts with the image's files at the mount point, unless you specify `:nocopy`. It keeps subsequent changes independently of the image. Up to four volumes can be mounted at once. One guest at a time can use each volume. Capybara's `volume` command can list, clone and remove them. `timmy volume rm pgdata` deletes the data. Back it up first. Whole devices can be attached to a guest using `disk=`.

### Run a Compose project

Save this as `compose.yaml` on your computer. It uses the [Compose service syntax](https://docs.docker.com/reference/compose-file/services/). PostgreSQL keeps its data on a named volume. The client waits for a successful health check, connects to the hostname `db` on the project network and prints `42`.

```yaml
services:
  db:
    image: postgres:19
    environment:
      POSTGRES_PASSWORD: "${PASSWORD}"
    volumes: [pgdata:/var/lib/postgresql]
    ports: ["127.0.0.1:5432:5432"]
    healthcheck:
      test: [CMD, pg_isready, -q, -h, "127.0.0.1", -U, postgres]
      interval: 1s
      start_period: 60s
      start_interval: 1s
  client:
    image: postgres:19
    depends_on:
      db:
        condition: service_healthy
    environment:
      PGPASSWORD: "${PASSWORD}"
    command: [psql, -XqAtw, -P, pager=off, -h, db, -U, postgres, -c, "SELECT 6 * 7"]
volumes:
  pgdata: {}
```

Create `.env` next to it with a line `PASSWORD=your-own-random-password`. The file and the output of `config` contain the password in plain text. Use `config -q` to validate without printing values. Upload both files with [SFTP](#work-with-files) and open an SSH session.

```sh
sftp root@192.168.1.20 <<'EOF'
mkdir /shop
put compose.yaml /shop/compose.yaml
put .env /shop/.env
EOF
ssh root@192.168.1.20
```

At the Capybara prompt, run the following. Wait for `db  healthy` before using `exec`.

```text
cd shop
timmy compose config -q
timmy compose up -d
timmy compose ps
timmy compose port db 5432
timmy compose logs client
timmy compose exec -T db psql -U postgres -c 'SELECT version()'
timmy compose down
```

`up` in the foreground shows the logs. Ctrl-T detaches and Ctrl-C asks the supervisor to stop. `ps` shows services and port mappings. Specify service names after `ps` or `logs` to narrow the output. `guests` also lists each service under its project. `port db 5432` prints the published address and port for the database. For UDP use `port --protocol udp dns 53`. `exec db sh` opens a terminal in the existing container. `-T` runs a command without a terminal. `down` and `stop` stop the project in reverse dependency order and retain `shop_pgdata`. Start it again to reuse that data. From another computer, `ssh root@192.168.1.20 'timmy compose -f shop/compose.yaml ps'` addresses the same project.

- Timmy searches the current directory for `compose.yaml`, `compose.yml`, `docker-compose.yml` or `docker-compose.yaml` and picks up the first corresponding override file such as `compose.override.yaml`. With explicit `-f` options, it [merges only those files in order](https://docs.docker.com/compose/how-tos/multiple-compose-files/merge/).
- `.env` beside the base file supplies variables. Repeated `--env-file` options replace that default. Later files can use and override earlier values. Command-line paths start in the shell's current directory. All input files must be under the directory of the first Compose file. It also sets the base for `env_file` and relative binds. Each file can be up to 256 KiB.
- Select [profiles](https://docs.docker.com/compose/how-tos/profiles/) with `--profile test`, repeat the flag or enable all with `--profile '*'`. Without that flag, `COMPOSE_PROFILES` can list profiles separated by commas in the environment file. Naming a service directly enables it and selects its dependencies. There is room for eight additional files and profiles together.
- The supervisor uses the directory name in lowercase, dropping dots and leading dashes and underscores. At the root of a disk, it uses `default` on the main disk and `disk-` plus the first eight UUID digits on other disks. Both mount paths select the same project. Use `-p shop` if the result is empty or longer than 36 characters, or when two drives share a UUID prefix. A top-level `name` or `COMPOSE_PROJECT_NAME` in `.env` also affects the names of generated volumes. Explicit `-p` takes priority. Use it for projects in different folders with the same basename.
- With `MMU=shadow`, one service at a time can hold the project’s hardware acceleration context. Other services run concurrently using Roomette’s translators.
- Use `config --services`, `config --images`, `config --profiles` or `config --volumes` to inspect names without printing environment values. For example, `timmy compose -f compose.yaml -f ci.yaml --env-file test.env --profile test config --services` lists the services for that combination.
- `up -d db` starts selected services and their dependencies. `run` is an alias for `up`. For a one-shot job use `timmy compose run --exit-code-from client`. Once the client finishes, Timmy stops the other services and returns the client’s exit status. A failed required health check stops startup. Supported dependencies are `service_started`, `service_healthy` and `service_completed_successfully`. Services can restart with `always`, `unless-stopped` or `on-failure[:N]` while the supervisor runs.
- Use a volume's `name: /mnt/archive/.volumes/pgdata` to place it on a particular disk. Add `external: true` to require an existing volume. A named volume belongs to one service at a time. Multiple services can bind the same host directory.
- Each service runs in a separate Linux guest with its own memory and CPUs. The project supports up to eight services, four distinct mounts and eight published ports. Each service can join one local network with DNS aliases. Mark it `internal: true` for an isolated network.
- Use published images and explicit host ports. Image builds, privileged containers, multiple replicas, external networks and the Docker daemon API are outside this implementation. `config` reports unsupported settings before launching services.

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

The settings in a `.vm` file use plain `key=value` words. Without `disk=` the container root is temporary, so the image must fit in the guest's memory and is downloaded again at every start. Registry logins are held in memory, so an automatic pull of a private image needs a fresh login after reboot.

## After an error

With `restart=on`, a guest starts again if its Linux panics or halts, if Roomette or a native app exits with an error, or if Capybara ends it because it used too much memory. Use `restart=always` to include successful exits and a guest's `poweroff`. The first time this takes a second, then two, four and so on, up to a minute. After ten minutes without an error it is a second again. `ps` shows how often this happened and why, and the guests that are about to start. Their `log` goes on.

Ctrl-] and `kill NAME` stop the guest even with `restart=always`. Both can cancel a pending console restart. Ctrl-T detaches without cancelling the restart. A Linux guest's `reboot` restarts it regardless of the policy. A container ends with its program, and an exit status other than 0 counts as an error.

If Capybara itself crashes, it shows the message, resets the machine after 5 seconds and starts again. The file `crash.log` has the message and the last lines of the console, the newest crash first, up to 32 KiB. **Read it before you pass it on.** Whatever was on the console is in it, but never the password, which the console does not show. On a Raspberry Pi and some PCs [a watchdog](kernel.md#recovery) does the same if the system hangs. After three crashes within a few minutes, guests do not start by themselves until the next `reboot`, and the shell and `ps` say so.

To read a message on the screen instead, type `touch crash.stop`. As long as this file exists, a crash stops the machine for good, a hang too, and there is no watchdog. `rm crash.stop` ends this. The file counts from the moment the disk is mounted.

## Give a guest its own address

With `network=own`, a guest is a computer of its own in your network, like a virtual machine with a bridged port. All its TCP and UDP ports are reachable at its address without `forward`, and two guests can use the same port.

```text
write web.vm guest=mola disk=web network=own
start web
net
```

Up to 12 guests can each have an address of their own. This limit is separate from the 63 process slots. Other guests can share the host address. The router gives the address by DHCP and learns the guest's name. `net` shows the address and the MAC of each guest, and `ps` and `guests` show the address. The MAC comes from the machine's MAC and the guest's name. It stays the same, so a router can always give the guest the same address. Two guests with one name cannot run with their own addresses at the same time. When a guest ends, Capybara returns its address to the router.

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

Use an SSH client for commands and an SFTP client for files. Both use TCP port 22. The examples use `192.168.1.20`. Substitute the address shown by `ssh` on your machine.

### Choose the password

At first boot, choose a keyboard layout if asked, then enter a password of at least eight characters twice. This starts SSH and SFTP. Pressing Enter skips setup and leaves remote access off. Run `password` on the physical or serial console to set or reset the password later. Anyone with access to that console controls the machine.

- `ssh` shows the address and Ed25519 host key fingerprint. Compare it with the fingerprint your SSH client shows **before entering the password**.
- `ssh off` disconnects every session and disables remote access across restarts. Use `ssh on` locally to enable it again. Changing the password disconnects existing sessions and preserves this setting.
- `keyboard us`, `keyboard uk`, `keyboard de` and `keyboard ch` change the USB layout. The machine keeps a salted password hash on the main disk. Without a writable disk it skips setup.

### Use SSH and SFTP

The only account is `root`. It has full administrative access, including guest consoles, updates and power controls. Use a trusted management network.

```sh
ssh root@192.168.1.20
ssh root@192.168.1.20 'guests'
ssh root@192.168.1.20 'timmy run -d --name web -p 8080:80 nginx'
ssh -t root@192.168.1.20 'timmy exec -it web sh'
sftp root@192.168.1.20
```

For QEMU, start with `SSH_PORT=2222 make run`. Connect with `ssh -p 2222 root@127.0.0.1` or `sftp -P 2222 root@127.0.0.1`. QEMU binds this port to your computer's loopback interface.

With the [Zsh host tools](host-shell.md), `ssh console@192.168.1.20` opens the yellow overview in your terminal. The alias uses the same credentials and administrative privileges as `root`. Start typing for Zsh, press F2 for recovery, or press Ctrl-D at the overview to disconnect. `exit` from either shell returns to this overview. Use `root` for plain Zsh, scripts, file transfers and tunnels.

Each session starts at `/`. A Go-only image runs one Capybara command per SSH request. Use single quotes around the entire remote command to preserve options and quoting for Timmy. An interactive SSH session has the same current-directory prompt as the local shell. `exit` or Ctrl-D leaves the shell. Use Ctrl-T to detach from a guest. Foreground Timmy commands report the guest's exit status to the SSH client.

For key login, create `/.ssh` once and upload your **public** key. The following SFTP commands install the first key. To give several administrators access, put one public key per line in a local `authorized_keys` file and upload that file instead. A replacement affects subsequent logins. Keep an existing session open until you have verified the new key.

```text
mkdir /.ssh
put ~/.ssh/id_ed25519.pub /.ssh/keys.new
rename /.ssh/keys.new /.ssh/authorized_keys
```

The file may be up to 64 KiB. Blank lines and comments are fine. The server skips certificates and lines with key options such as `command=` or `from=`. Password login remains available. Removing the file revokes key login. The host's private key and password record are inaccessible through SFTP.

Use a local tunnel to reach a TCP service published on loopback. For example, after `-p 127.0.0.1:5432:5432`, run the following on your computer.

```sh
ssh -N -L 127.0.0.1:15432:127.0.0.1:5432 root@192.168.1.20
```

Connect your database client to `127.0.0.1:15432`. SSH forwards only to TCP ports explicitly published on the host's loopback interface. Remote forwards and UDP tunnels are unavailable.

### Use the web console

The web console shows what runs, how busy it is and what it prints. It can start, stop and restart a workload, and open a shell in a container or on the machine. **Run** starts a container, a Compose project, a Debian virtual machine or an uploaded Linux program. **Storage** manages volumes, USB drives and files. **Machine** has updates, restart, health, events, SSH keys and the password. **It is off by default.** Choose a password first, then turn it on at the machine or over SSH.

```text
web on
web
```

`web` shows the address, such as `https://192.168.1.20:8443`, and the SHA-256 fingerprint of the certificate. The machine makes its own certificate, so the browser warns at the first visit. **Compare the fingerprint in the browser's certificate details before entering the password.** Sign in with the password of `root`.

- `web off` ends every session and keeps the console off across restarts. SSH goes on.
- A session ends after an hour without use, after 12 hours or when the password changes. The page keeps it for its browser tab only.
- Use the address of the machine or a local name such as `capybara.local`. The console refuses names from the Internet.
- Stop and restart end a workload at once, like a loss of power.
- **Run** shows the `NAME.vm` file that it saves, with the keys of [this table](#describe-a-guest). It makes a new volume if the name is not there yet. If the workload cannot start, neither the file nor the volume remains.
- A Compose project saves its file but has no `NAME.vm`. Start it again after a restart of the machine.
- **Download** of a volume takes a [snapshot](#back-up-and-restore-volumes) and gives a `.gz` file, like `volume export NAME --clone --gzip`. **From a file** makes a new volume of such a backup or of a raw disk.
- **Remove** deletes the settings of a workload that is off. Its volumes stay until you delete them in **Storage**.
- Formatting a drive needs the shell or SSH.
- **Upload an update** takes the same `.update` package as [SFTP](#update-capybara), and keeps it only if the check succeeds. **Install and restart** then writes the free slot. Sign in again after the restart.
- A new password needs the current one. It ends every other session, here and over SSH. New SSH keys go to `/.ssh/authorized_keys`, whose other lines stay as they are.
- While the console is on, it needs TCP port 8443. If a workload publishes that port, `log webd` says so.

With QEMU, `FORWARD=8443 make run` leads `https://127.0.0.1:8443` to the console.

### Use Mole for temporary access

[Mole](https://github.com/adrianliechti/mole) gives people access to a machine for up to an hour, after an approval if you want that. Capybara connects to its controller by itself, so **this needs no open port, no password and no saved public key**. It works next to SSH or instead of it. The client is part of every image with a network. With [Zsh in the image](host-shell.md), a session opens there, and `mola` and `timmy` are at hand.

In the Mole console, create an enrollment for **Linux**. Then enter the address of that console and paste the token, which works once and for ten minutes.

```sh
system mole join https://mole.example.com
system mole
```

`system mole` then says `Connected to https://mole.example.com`. From your computer, open a shell.

```sh
mole ssh --service administrator --reason 'Look at the logs' capybara
```

After you have tried that, `ssh off` closes SSH. Keep a password for the machine's own console.

- **Every session is root.** Capybara has no other accounts, so it offers only the profile `administrator` and refuses grants for `standard`.
- Sessions run Zsh, single commands and SFTP. For ports use [tunnels](#open-a-tunnel-with-mole) rather than `ssh -L`.
- A session ends when its grant does, or when somebody revokes it. A grant that is still valid goes on after a restart of the machine.
- The connection starts by itself whenever the machine is enrolled. `system mole leave` ends it with every session and deletes the enrollment. Unenroll the machine in the Mole console too. If you do only that, Capybara deletes its side as soon as it hears of it.
- `log moled` on the console, or `ssh root@HOST 'log moled'`, shows who got access and who connected since the start. The controller has the full audit log.
- The clock must be right. On a machine without one, Mole waits for the [time server](#set-the-clock).
- A machine that was offline for more than a week has to leave and join again.
- For a controller without a public certificate, upload its `ca.pem` and use its address for agents, as in `system mole join --ca /ca.pem https://mole.example.com:8443`.
- An image without Zsh has the same as `mole`, `mole leave`, `mole join URL TOKEN [/ca.pem]` and `mole ports 8080=Shop,5432`.

#### Open a tunnel with Mole

A tunnel leads from your computer to a TCP port that a workload publishes, also one on the loopback interface only. Somebody has to enable the port on the machine first, with a name if you like.

```sh
timmy run -d --name db -p 127.0.0.1:5432:5432 -e POSTGRES_PASSWORD=secret postgres
system mole ports 5432=Database 8080=Shop
```

Then open the tunnel on your computer, and use `127.0.0.1:5432` there.

```sh
mole tunnel --reason 'Check an order' capybara Database
```

- **Whoever may use a port gets no shell.** Mole does not treat it as elevated access, so it may need no second administrator. Enable only what those people may reach.
- `system mole ports` shows the list. Setting it replaces the whole list, up to 32 ports. `system mole ports off` clears it. Access to a port that is no longer there ends at once, with its connections.
- The ports of Capybara itself, such as SSH and the web console, are not available, and neither are those of guests with [their own address](#give-a-guest-its-own-address).
- A new connection takes up to a second to open. After that, data flows without that delay.

### Commands and automation

Use SSH exec for scripts. For example, `ssh root@192.168.1.20 'guests --json'` prints a JSON array, including `[]` on a fresh installation. Check the SSH exit status before using the result.

| Task | Command inside Capybara |
| --- | --- |
| Inspect CPU, memory, network and hardware | `machine` or `machine --json` |
| List guests, restart state, ports and Compose services | `guests` or `guests --json` |
| List devices, mounts, UUIDs and USB paths | `disk` or `disk --json` |
| Mount or release external filesystems | `disk mount usb [ro]` or `disk unmount usb` |
| Measure sequential and random file I/O | `disk test /mnt/SHARE 4` |
| List block volumes, their sizes, owners and dependants | `volume` or `volume --json` |
| Start, inspect, attach or stop a saved guest | `start web`, `log web`, `attach web`, `kill web` |
| Show, start or stop the [web console](#use-the-web-console) | `web`, `web on`, `web off` |
| Show, start or end the [connection to Mole](#use-mole-for-temporary-access) | `mole`, `mole join URL TOKEN`, `mole ports 8080=Shop`, `mole leave` |
| Read or clear the last crash log | `cat /crash.log`, `rm /crash.log` |
| Inspect running and fallback versions | `update` or `update --json` |
| Restart or shut down the machine | `reboot`, `poweroff` |

The guest summary omits command arguments and environment values. Administrators can still read guest files and logs. Treat these as sensitive.

### Work with files

Use SFTP to transfer project files, scripts, [guest configurations](#describe-a-guest) and updates. The paths are the same as in the shell. For example, to save and start a Debian guest on the default image, create `web.vm` on your computer, then transfer it.

```sh
printf '%s\n' 'guest=mola disk=web memory=512 forward=8080:80' > web.vm
ssh root@192.168.1.20 'volume create web 8192'
sftp root@192.168.1.20
```

At the SFTP prompt, enter the following.

```text
ls /mnt
put web.vm /web.vm
get /web.vm downloaded.vm
bye
```

Then run `ssh root@192.168.1.20 'start web'` and `ssh -t root@192.168.1.20 'attach web'`. To remove the guest, stop it and remove `/web.vm`. The disk remains until you run `volume rm web`.

SFTP checks a root-level `NAME.vm` file when you close it or rename it into place. Invalid settings leave the old file intact. Settings are limited to 1024 bytes. Changes apply on the next start. Stop a guest before deleting or moving its file.

For ordinary files, upload to a temporary name on the same disk and rename after a successful transfer. OpenSSH's `posix-rename@openssh.com` supports replacing a file in one operation. Ordinary SFTP rename needs an unused destination. Leave enough free space for both copies. `.volumes` is a read-only directory of block device names and sizes.

### Back up and restore volumes

Use an SSH command without a terminal (`-T`) for binary transfers. Redirect the stream on your computer. Import creates a new volume. It refuses to overwrite an existing one. An interrupted or invalid upload discards the private copy.

```sh
ssh -T root@192.168.1.20 'volume export web --clone --gzip' > web.gz.part &&
  mv web.gz.part web.gz
ssh -T root@192.168.1.20 'volume import restored --gzip' < web.gz
```

`--clone` takes a temporary copy-on-write snapshot, including for a running guest. The snapshot reflects a single point in time, like a disk after a sudden loss of power. For an application-consistent backup, quiesce the application or shut down the guest cleanly first. Without `--clone` a disk in use is refused. The temporary snapshot is released at the end of the transfer.

For a raw file, supply the exact byte count. A disk is padded with zeros to a whole MiB. An image keeps its original byte length. Capybara gzip backups include the size. For other gzip files, specify the uncompressed byte count as well as `--gzip`.

```sh
ssh -T root@192.168.1.20 'volume export web' > web.raw
ssh -T root@192.168.1.20 "volume import /mnt/archive/.volumes/web $(wc -c < web.raw)" < web.raw
make guest-mola
ssh -T root@192.168.1.20 "image import mola $(wc -c < build/mola.elf)" < build/mola.elf
```

Use `image=mola` in a guest file to run that launcher. The limit is 288 MiB per program image and 512 GiB per disk.

## Update Capybara

On a [Pi with the Zsh host tools](host-shell.md), keep `HOST_TOOLS=build/host-tools/bin` on the `make pi-default` command below. Use the direct SSH commands as shown or enter `ssh -t root@HOST console` to use the Go console.

When upgrading from a release that uses the `capy` account, use that name for the upload and reboot. After the new version starts, sign in as `root` with the same password or authorized key. The SSH host key stays the same.

A Raspberry Pi or a PC started from its own drive has two boot slots. To update it, upload the matching `.update` package to the main disk. Use a temporary name until the upload has finished. A full `.img` is for creating a new card or drive.

```sh
make pi-default
sftp root@192.168.1.20
```

At the SFTP prompt, check that `put` succeeds before renaming.

```text
put build/pi/capybara-default.update /update/capybara.part
rename /update/capybara.part /update/capybara.update
bye
```

On a PC use `make PLATFORM=pc pc-default` and upload `build/amd64/capybara-pc-default.update` to the same destination. The folder is created when SSH starts. Use `mkdir /update` if you have removed it.

```sh
ssh root@192.168.1.20 'update check' &&
  ssh root@192.168.1.20 'reboot'
```

- `update check` verifies the target machine, length and checksum without writing either boot slot. The checksum detects damage. Packages are unsigned, so use a trusted build.
- Only an explicit `reboot` from SSH or the local console installs `/update/capybara.update`. A power cycle or crash recovery skips the inbox. A bad file cancels the reboot. Replace it or remove it to restart normally.
- The kernel checks the package again, writes the inactive slot, consumes the file and verifies the slot before trying it. This can take several minutes. While it works, `update --json` reports `"busy":true`. Other SSH channels can still work with unrelated files. Wait for `Installed` before reconnecting.
- A reboot ends running guests abruptly. Shut them down first if needed. Guests follow their [boot settings](#describe-a-guest) on the next start.
- Reconnect and run `update` or `update --json`. Check the version and wait for `state` to become `kept`. The new version must stay healthy for a minute, including networking and the SSH listener when enabled. A crash, premature restart, power failure during the trial or five minutes without readiness triggers a return to the old slot. `taken_back` and `reason` explain a rollback.
- `update switch` tries the other installed version without processing the inbox. It also has to pass the trial. Keep a backup before any change that would make a disk incompatible with the previous version.

QEMU's `virt` and `microvm` machines and PCs started from the removable EFI loader have no update slots. Start a new kernel there. A build version contains the date and Git commit, with `-changed` for a modified checkout. `make VERSION=NAME` overrides it.

### Settings in /etc

Capybara keeps its own settings and keys in `/etc` on the main disk: `password`, `hostname`, `keyboard`, `cloud.id` and `wifi.key`, and the folders `ssh`, `web` and `mole`. Zsh, SFTP and containers cannot open them. `/etc` in Zsh shows other files, which the kernel makes. The keys of people stay in `/.ssh/authorized_keys`.

A version from before 2027 has these files in the root of the disk. The first start of a newer version moves them. **A version from before 2027 then finds no password, so SSH stays off if you go back to it**, with `update switch` or because the new version fails its trial. Choose the password on the console again in that case.

### Moving from HTTPS management

An older disk with management enabled starts SSH after the upgrade. A disk with management off stays local. The existing password and any SSH host key carry over. The new version has no `capy` client, and its [web console](#use-the-web-console) is off until you run `web on`. Until then, port 8443 is available to workloads.

If an upgraded disk already has `/.ssh/authorized_keys` or `/update/capybara.update`, those files may have belonged to another application. The first boot keeps password access and ignores pre-existing keys. Review both paths, move aside anything unintended, then run `ssh on`. A pending package blocks a normal reboot until reviewed or removed.

The following table maps the old client and HTTP routes to the new interfaces. Run Capybara commands over SSH. Run file operations in an SFTP client.

| Previous client or route | Replacement | What changes |
| --- | --- | --- |
| `capy login`, `logout`, `api`, `/v1/session` | `ssh root@HOST`, `exit`, local `ssh` | Verify the SSH host key. Each connection authenticates independently. |
| `capy console`, `run`, `timmy`, `/v1/command` | `ssh root@HOST` or `ssh root@HOST 'COMMAND'` | Use `-t` for a terminal and `-T` for redirected input or output. |
| `capy guests`, `disks`, `/v1/machine` | `guests --json`, `disk --json`, `machine --json` | Omit `--json` for a human-readable view. |
| Guest creation and settings at `/v1/guests` | SFTP `put`, `rename`, `rm` on `/NAME.vm` | Creating a file saves the settings. Starting the guest is a separate command. |
| `capy start`, `stop`, `console NAME`, `logs` | `start NAME`, `kill NAME`, `attach NAME`, `log NAME` | Use Ctrl-T to detach. `kill` ends the guest immediately. |
| `capy files`, `put`, `get`, `/v1/files` | SFTP `ls`, `put`, `get` | Directories, rename and file removal use the same session. |
| `/v1/volumes`, `/v1/images`, `capy import`, `export`, `image` | `volume --json`, `volume create`, `volume clone`, `volume rm`, [SSH transfers](#back-up-and-restore-volumes) | Disk and program data stream over a separate SSH channel. |
| `/v1/downloads` | Authenticated `volume export` or SFTP `get` | One-use browser links are retired. |
| Crash log and power controls under `/v1/machine` | `cat /crash.log`, `rm /crash.log`, `reboot`, `poweroff` | Read the crash log from the shell. |
| `capy update`, `/v1/update` | [SFTP staging](#update-capybara), `update check`, `reboot`, `update switch` | Reconnect to check `update --json` after a reboot. |

If the old version still runs, use its own `capy update build/pi/capybara-default.update` once. After it announces that the machine is restarting, check the host key on the console with `ssh` and confirm the new version with `ssh root@192.168.1.20 update`. The old client waits for HTTPS and cannot confirm this release. Stop that wait with Ctrl-C after the upload has been acknowledged.

For offline installation or recovery, shut down the machine and connect the card or drive to a computer. **Verify the device name and unmount its filesystems first.** This command writes a boot slot while keeping files and volumes.

```sh
go build -o build/disk ./cmd/disk
sudo build/disk update /dev/DEVICE build/pi/capybara-default.update
```

## Run on a PC

`make PLATFORM=pc run` starts an emulated PC with UEFI, an NVMe drive and an Intel 82574L. **This has run in QEMU and on a [Hetzner Cloud server](hetzner.md), never on a physical PC.** For a first attempt on hardware, build with `make PLATFORM=pc pc` and copy `build/amd64/efi-default/EFI` to a USB stick with FAT32.

A PC that starts by itself, and takes [updates](#update-capybara), needs `build/amd64/capybara-pc-default.img` from `make PLATFORM=pc pc`, or `capybara-pc-base.img` without guests, on its first NVMe drive, or on a SATA or SCSI disk if there is none. On a cloud server, use [the snapshot script](hetzner.md). Write it there from another system, for example with `dd`. **This erases the drive.** The first start turns the rest of it into space for volumes.

The same images start from a USB stick. `make desktop-pc` builds one with the [desktop](desktop.md#on-a-pc).

- The PC needs UEFI without Secure Boot and at least 2 GiB of RAM. The memory from 1 GiB to 1 GiB + 32 MiB must be free. The CPU needs pages of 1 GiB, which some small Atom and Celeron models from before 2016 do not have.
- The shell is on the screen, in the picture that the firmware has left there, and on the first serial port (COM1). It takes a USB or PS/2 keyboard, whose layout `keyboard` changes.
- The power button does the same as `poweroff` in QEMU. On a physical PC, the firmware may keep it for itself and switch off at once.
- A device that Capybara does not know stays alone. Without a disk or a network, the shell still starts and says what is missing.

`make PLATFORM=pc ARCH=arm64 run` starts an emulated **ARM64 server** with UEFI. It has run in QEMU and on a [Hetzner Cloud server](hetzner-debian.md). The [loader finds free RAM through UEFI](kernel.md#startup-through-uefi), so RAM can start anywhere within the supported physical address range. The server still expects devices like QEMU's `virt`, including a PL011 serial port and a GIC interrupt controller. It uses the same disks and USB devices as a PC and VirtIO for the screen. Networking prefers VirtIO. With no VirtIO network device it also runs with QEMU’s Intel 82574L, Intel 82576 and Realtek RTL8139C+ controllers, using polling. See [the emulator tests](network-performance.md#repeating-the-tests). There is no image of a disk that takes updates.

| Part of the PC | Works in QEMU or on the server | Never run at all |
| --- | --- | --- |
| Screen | UEFI's picture with 32 bits for each dot, VirtIO graphics | Other formats. The screen then stays dark. The monitor's own size from its EDID, which QEMU's firmware does not pass on. Only an EDID in the loader for a test has shown that this works |
| Disks | NVMe, SATA through AHCI, VirtIO SCSI with disks that are there at the start | Disks that turn, SATA behind a controller in RAID mode |
| USB keyboards and disks | xHCI, the controller for USB 3 | Taking it over from the firmware, ports that an older chipset shares with USB 2 |
| PS/2 keyboard | The controller of QEMU and of the server | One in a physical PC |
| Network | VirtIO, Intel 82574L, Intel 82576, Realtek RTL8139 in C+ mode | Intel 82579, I210, I211, I217, I218, I219, I225, I226, I350, 82583V. Realtek RTL8111 and RTL8168 |

The drivers for the network controllers in the last column follow what other systems do. The Intel I210, I211, I225, I226 and I350 are close to the 82576, and the I217 to I219 to the 82574L. The descriptors of the Realtek driver work with the RTL8139 in QEMU, but its other registers are different. There is no driver for Realtek's RTL8125 or for WiFi. The shell shows the number of a controller that it does not know. On x86-64, Capybara takes the first linked controller or VirtIO device it finds.

### Disks of a PC

**The main disk is the first that belongs to Capybara:** NVMe, then SATA in the order of the connectors, then SCSI, then USB. Capybara also scans secondary USB disks for [external filesystems](external-disks.md). Use `disk mount sata` to scan a secondary SATA disk manually. `disk` shows them:

```text
nvme    244198 MiB, not in use
sata    476940 MiB, Samsung SSD 860, not Capybara's
```

`disk format sata` prepares an empty disk, and `disk format sata erase` one that has data, **which is lost**. The first disk that you prepare is the main one from the next start on. An image that `cmd/disk create` made also works.

A SATA disk prepared while there is a main disk stays a secondary disk. Use `disk label sata archive` and refer to it by [name or UUID](#choose-a-stable-disk-path). A guest can also have all of a disk that Capybara has not prepared, with `disk=sata`. The next ones are `sata2` to `sata5`. The disks of a VirtIO SCSI controller, which cloud servers have, are `scsi` to `scsi4` and work the same way. Capybara looks for them only when it starts. A CD drive counts too, and the names change if you use other connectors.

- SATA and NVMe drives need 512-byte logical sectors. USB mass storage also accepts 1024, 2048 and 4096-byte sectors.
- If a request fails, the shell shows it in the list of `disk`, with the sector. A disk that does not answer for 40 seconds is given up until the next start. The rest of the machine goes on.
- If the firmware's setup has the SATA controller in RAID or IDE mode, choose AHCI. Another system on the PC may not start any more after that.
