# Capybara on a Hetzner Cloud server

This guide makes a snapshot with Capybara in your Hetzner project and starts servers from it. Capybara is then the only system on the server. It uses the whole disk and takes [updates](machines.md#update-capybara). To try it without giving up Debian, or on ARM64, start [Capybara next to Debian](hetzner-debian.md).

It was tried on an x86-64 `cpx22` with 80 GB and a `cpx42` with 320 GB.

| | |
| --- | --- |
| Works | The public IPv4 address through DHCP, the whole disk, SSH and SFTP, the yellow console over SSH, Zsh, `timmy run`, `mola`, updates |
| Not tried yet | A larger disk after the first start |
| Not available | IPv6, private networks, SSH keys and user data from Hetzner (cloud-init), an image for ARM64 |

## What you need

- A server type that starts through UEFI. CPX does. Users report that [CX starts through the BIOS](https://github.com/nix-community/srvos/issues/732), where Capybara cannot start. CAX is ARM64, for which there is only [the way next to Debian](hetzner-debian.md).
- A disk of 40 GB or more, since the snapshot is made on one of that size.
- `hcloud`, with a context or an API token in `HCLOUD_TOKEN`, and `xz`.
- The [requirements of a normal build](../README.md) with the checkouts `../roomette`, `../mola` and `../timmy`, and for Zsh those of the [host tools](host-shell.md#build).

## Make the snapshot

```sh
HOST_TOOLS_FETCH=1 RUST_TOOLCHAIN=1.100.0 make PLATFORM=pc host-tools
make PLATFORM=pc HOST_TOOLS=build/amd64/host-tools/bin pc-default
sh tools/hetzner/image.sh build/amd64/capybara-pc-default.img x86 VERSION
```

**Without `HOST_TOOLS` the image has neither Zsh nor the yellow console.** The build says which one it made. `VERSION` is a name for the snapshot.

Hetzner has no upload for images. The [script](../tools/hetzner/image.sh) creates a temporary server and an SSH key, writes the image to the server's disk from the rescue system, compares the checksum and makes the snapshot. Then it deletes the server and the key. The server is billed for that time, and the snapshot until you delete it. If the script says that it could not delete something, do that yourself.

| Variable | Meaning |
| --- | --- |
| `LOCATION` | Where the temporary server is, `hel1` by default. The snapshot works everywhere |
| `SERVER_TYPE` | Its type, `cx23` by default. A larger disk makes a snapshot that needs a disk of that size |
| `PRIMARY_IPV4`, `PRIMARY_IPV6` | IDs of Primary IPs without a server, if the project is at its limit. They must be in the same location, and stay in the project |

Do not make a snapshot of a server on which Capybara has started. All servers from it would have the same SSH host key and password.

## Create a server

```sh
hcloud image list --type snapshot
hcloud server create --name capybara --type cpx22 --location hel1 --image SNAPSHOT_ID
```

To replace the system of an existing x86-64 server, which keeps its IP address, use `rebuild`. **This erases its disk.**

```sh
hcloud server rebuild --image SNAPSHOT_ID SERVER
```

The first start turns the rest of the disk into space for volumes.

## Choose the password

Open the server's console in the Hetzner Cloud Console. The first start asks for a [password](machines.md#choose-the-password). Choose a strong one, because it opens SSH to the internet. There is no default password. The console uses a US keyboard layout at first.

Then add your SSH key from your computer. Compare the fingerprint with the one that `system ssh` shows in the console. A second file for host keys avoids a warning if another system had the address before. This replaces the keys that are on the server.

```sh
SERVER=203.0.113.10
sftp -o UserKnownHostsFile=~/.ssh/known_hosts_capybara root@$SERVER <<EOF
-mkdir /.ssh
put $HOME/.ssh/id_ed25519.pub /.ssh/authorized_keys
EOF
```

The password still works. A Hetzner firewall can restrict who reaches port 22.

## Try it

```sh
ssh -o UserKnownHostsFile=~/.ssh/known_hosts_capybara root@$SERVER
system machine
system disk
timmy run -it alpine
timmy run -d --name web -p 8080:80 nginx
mola
```

The web server is public at `http://SERVER:8080`. Log in as `console@` instead of `root@` for the yellow overview. In the overview, typing opens a shell and `exit` returns. F2 opens the recovery console and `zsh` leaves it. See [Run and manage virtual machines](machines.md) and [the host shell](host-shell.md).

To install a new version, upload `build/amd64/capybara-pc-default.update` as described in [Update Capybara](machines.md#update-capybara). The server keeps its files.

## If something is wrong

| Problem | Check |
| --- | --- |
| `Primary IP limit exceeded` | Ask Hetzner for a higher limit, or set `PRIMARY_IPV4` and `PRIMARY_IPV6` |
| The server does not start Capybara | Does its type start through UEFI? |
| `zsh` needs an image with host tools | The image was built without `HOST_TOOLS` |
| No SSH | Has a password been chosen in the console? Does a Hetzner firewall allow port 22? |
| SSH warns about the host key | Another system had the address before. Compare the fingerprint in the console |
