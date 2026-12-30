# Capybara next to Debian on a Hetzner Cloud server

This guide starts Capybara on a server next to its Debian. Debian stays on the server's own disk, and Capybara keeps its files on a separate volume. A reboot returns to Debian. To give Capybara the whole server, see [Capybara on a Hetzner Cloud server](hetzner.md). For ARM64, this is the only way.

It was tried with Debian 13 on two servers: x86-64 with 4 AMD CPUs and 16 GB, and ARM64 with 2 Ampere CPUs and 4 GB.

| | |
| --- | --- |
| Works | VirtIO network with the public IPv4 address, SSH, volumes, the web console with its keyboard, Zsh, `timmy run` |
| Not tried yet | `mola` when started this way |
| Not available | IPv6, updates with `system update`, as there are no slots for them |

## What you need

- A server that starts through UEFI. In Debian, `ls /sys/firmware/efi` must succeed.
- An empty **volume** of 10 GB in the same location, attached to the server. Everything on it is erased.
- On your computer, the [requirements of a normal build](../README.md) with the checkouts `../roomette`, `../mola` and `../timmy`, and for Zsh those of the [host tools](host-shell.md#build).

Set these in the terminal on your computer. The ID of the volume is in the Hetzner console and in `ls /dev/disk/by-id` on the server.

```sh
SERVER=203.0.113.10
VOLUME=/dev/disk/by-id/scsi-0HC_Volume_12345678
```

## Build the image and the disk

```sh
HOST_TOOLS_FETCH=1 RUST_TOOLCHAIN=1.100.0 make PLATFORM=pc host-tools
make PLATFORM=pc HOST_TOOLS=build/amd64/host-tools/bin build/amd64/efi-default/EFI/BOOT/BOOTX64.EFI
build/amd64/disk create build/hetzner.img 10240
```

For an **ARM64** server, use these commands instead. In the steps below, the image is then `build/efi-default/EFI/BOOT/BOOTAA64.EFI`, and on the server `BOOTAA64.EFI` in place of `BOOTX64.EFI`.

```sh
HOST_TOOLS_FETCH=1 RUST_TOOLCHAIN=1.100.0 make host-tools
make PLATFORM=pc ARCH=arm64 HOST_TOOLS=build/host-tools/bin build/efi-default/EFI/BOOT/BOOTAA64.EFI build/disk
build/disk create build/hetzner.img 10240
```

The image has about 100 MB. **Without `HOST_TOOLS` it has neither Zsh nor the yellow console**, and a later build without it replaces the file. The build says which one it made. `10240` is the size of the volume in MiB.

## Prepare the volume

**This erases the volume.** Check first that it is the right one and that it is empty.

```sh
ssh root@$SERVER "readlink -f $VOLUME; lsblk -o NAME,SIZE,MOUNTPOINTS $VOLUME; grep HC_Volume /etc/fstab"
```

If Hetzner mounted it, unmount it and remove its line from `/etc/fstab`. Debian cannot mount it any more afterwards. Then write the disk:

```sh
ssh root@$SERVER "umount $VOLUME; blkdiscard -f -z $VOLUME"
gzip -1 < build/hetzner.img | ssh root@$SERVER "gunzip | dd of=$VOLUME bs=1M iflag=fullblock conv=sparse,fsync,notrunc"
```

`umount` reports an error if the volume was not mounted. That is fine. Do this only once. A new version of Capybara needs just the next step.

## Copy Capybara and start it

The image goes on Debian's EFI partition, in a directory of its own.

```sh
ssh root@$SERVER 'mkdir -p /boot/efi/EFI/capybara && df -h /boot/efi'
ssh root@$SERVER 'cat > /boot/efi/EFI/capybara/NEW.EFI && sync && sha256sum /boot/efi/EFI/capybara/NEW.EFI' < build/amd64/efi-default/EFI/BOOT/BOOTX64.EFI
shasum -a 256 build/amd64/efi-default/EFI/BOOT/BOOTX64.EFI
```

If both checksums are the same, continue **in Debian**. Check with `findmnt /boot/efi` that the partition is `/dev/sda15`, and change `-d` and `-p` if it is another. With a volume attached, it can be `/dev/sdb15`.

```sh
mv /boot/efi/EFI/capybara/NEW.EFI /boot/efi/EFI/capybara/BOOTX64.EFI
efibootmgr -q -C -d /dev/sda -p 15 -L Capybara -l '\EFI\capybara\BOOTX64.EFI'
efibootmgr -n $(efibootmgr | sed -n 's/^Boot\(....\).* Capybara.*/\1/p') && reboot
```

This starts Capybara once. The entry was gone after a restart, so repeat the last two commands each time. If `efibootmgr` still lists one, skip the second command.

## Choose the password

Open the server's console in the Hetzner Cloud Console. The first start asks for a [password](machines.md#choose-the-password). Choose a strong one, because it opens SSH to the internet. There is no default password. The console uses a US keyboard layout at first.

Compare the fingerprint that `system ssh` shows there with the one that SSH shows. Capybara has a different host key than Debian at the same address, so SSH warns when you switch between them. A second file keeps them apart:

```sh
ssh -o UserKnownHostsFile=~/.ssh/known_hosts_capybara root@$SERVER
```

## Try it

```sh
system machine
system disk
timmy run -it alpine
timmy run -d --name web -p 8080:80 nginx
```

The last one is public at `http://SERVER:8080`. A Hetzner firewall can restrict that, and SSH too. See [Run and manage virtual machines](machines.md) and [the host shell](host-shell.md).

In the console, typing leaves the yellow overview and `exit` returns to it. F2 opens the recovery console and `zsh` leaves it.

## Return to Debian

Restart the server with `reboot` in the recovery console, or from the Hetzner Cloud Console. Stop your guests first. Capybara's files stay on the volume.

To remove Capybara, delete `/boot/efi/EFI/capybara` in Debian and then the volume.

## If something is wrong

| Problem | Check |
| --- | --- |
| Debian starts instead | The boot entry applies once. Set it again |
| `zsh` needs an image with host tools | The image was built without `HOST_TOOLS` |
| No SSH | Has a password been chosen in the console? Does a Hetzner firewall allow port 22? |
| `system disk` does not show Capybara's disk | Is the volume attached? Capybara looks for volumes only when it starts |
| The disk `scsi` is "not Capybara's" | That is Debian's disk. Capybara leaves it alone |
