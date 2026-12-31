# Capybara on a Raspberry Pi 4 or 5

The same kernel as on QEMU runs from an SD card, with files, volumes, Linux guests on several CPUs, networking and [remote management](machines.md#manage-from-another-computer). One card works in both boards.

**The cards run on a physical Pi 5 with 16 GB. No physical Pi 4 has booted them yet.** Both boards pass their [tests](#implementation-and-tests) in an emulator. Start with the [checklist](#first-start-on-a-board).

| On the physical Pi 5 | |
| --- | --- |
| Works | The start from the card, the screen, a wireless keyboard with its USB receiver, Ethernet, the card at 200 MHz, a USB stick with the disk of a Debian guest, root login over SSH, SFTP, an A/B update and Zsh over SSH |
| Not tried yet | An NVMe drive, a fan, the restart after a crash or hang, and the way back from a failed update |

## Choose and build a card

`task build:pi` builds two images. It needs Go 1.26 or later and GNU Make, and downloads the Pi 4's firmware once. The guests need the checkouts `../roomette`, `../mola` and `../timmy`.

| Image | Content |
| --- | --- |
| `build/pi/capybara-base.img` | The shell. [Import guest images over SSH](machines.md#back-up-and-restore-volumes) later |
| `build/pi/capybara-default.img` | Also the commands `mola` for Debian and [`timmy run -it IMAGE`](machines.md#run-a-container) for a container, both started on demand |

`make pi-base` builds only the first and needs none of them.

`make desktop-card` builds `build/pi/capybara-desktop.img`, which starts the experimental [desktop](desktop.md) with a terminal and a browser. It has run on an emulated Pi 5 but **not yet on a board**.

Two experimental drivers are **off by default**. Enable either or both when building a card or an update. Use the same options on subsequent builds to retain the drivers.

```sh
make pi-base PI_USB_C=on                     # USB-C host port
make pi-default PI_WIFI=on                   # supported USB Wi-Fi adapters
PI_USB_C=on PI_WIFI=on task build:pi         # both drivers on both cards
```

The standard USB ports, USB keyboards and Ethernet work with the default settings. See [USB-C](#usb-c) for the power requirements and [Wi-Fi](#wi-fi) for supported adapters.

For [Zsh and the host utilities](host-shell.md#build), build the static tools and use `make pi-default HOST_TOOLS=build/host-tools/bin`. This keeps the guest launchers and adds the [host commands](host-commands.md) to the same two-slot layout. After setup, type at the yellow overview to use Zsh. Run `help`, `ls -la`, `mola` or `timmy` at `root@capybara:/#`. Type `exit` to return to the overview. Press F2 there or Ctrl-] in the local shell for the recovery prompt `capybara:/>`. Type `zsh` there to return. Over SSH, use `ssh root@HOST` for Zsh, `ssh console@HOST` for an independent overview or `ssh -t root@HOST console` for recovery.

1. In [Raspberry Pi Imager](https://www.raspberrypi.com/documentation/computers/imager.html), choose **Use custom** and open the image. Select a spare card, verify the destination and skip OS customisation. **Writing the image erases that card.**
2. Insert the card with the Pi powered off. Connect a monitor to [HDMI0](https://www.raspberrypi.com/documentation/computers/getting-started.html#connect-a-display), a wired USB keyboard and a network cable to a router with DHCP. Then connect the power.

The emulated Pi 5 boots both cards with 1 GiB. Physical boards with that memory size remain unverified. The firmware must start the kernel at EL2 so it can [map the kernel into low RAM](../kernel/pi_arm64.s). Large guests may need more memory. The first start turns the rest of the card into space for volumes.

**To update a Pi and keep its files and volumes**, send it the file next to the image, such as `build/pi/capybara-default.update`, [over the network](machines.md#update-capybara). Do not copy files to the card. A computer shows drives called `CAPYBARA` and `CAPYBOOT`, and may offer to format the partition for the second version, which is empty at first. Decline that.

## First start on a board

The screen and serial line on a Go console image show output like the following. The [Zsh image](host-shell.md) puts healthy mount messages and update confirmations in `system logs`. Run `system disk` for current mounts and `system update` for slot status.

```text
Raspberry Pi 5  /  8 GiB  /  2400 MHz

Capybara OS  /  arm64
PCIe  /  nothing connected
SD card  /  WFS2 mounted, first start, volumes 29538 MiB, free 29537
2 USB devices, keyboard (US layout), presses 0
Ethernet  /  192.168.1.20

Welcome to Capybara OS. This machine has no password yet. Choose one, and you
can use SSH and SFTP from another computer.

Which keyboard is this?
```

Choose the layout of your keyboard and [a password](machines.md#choose-the-password). The Pi then shows its address and the SSH host key fingerprint and opens the shell.

Go through these steps in order. If one fails, the output up to there says the most, so take a photo.

1. **The green light blinks once a second.** The kernel runs, even if the screen stays dark.
2. **The banner is complete.** Each line reports its part on its own: PCIe on a Pi 5, SD card, USB, Ethernet.
3. **Files stay.** Type `write note hello`, then `reboot`, then `cat note`. The second start must not say `first start`.
4. **The network works.** Type `net`, `ping gateway` and `wget http://example.com`. `date` shows the right time and `a time server`.
5. **The card is fast and correct.** Type `disk`, then `disk test`. See [Speed](#speed) for what to expect.
6. **A guest runs.** Type `mola` with the default card. Ctrl-T returns to the shell.
7. **All CPUs work.** `ps` shows the guest's CPUs, and `nproc` in the guest counts them. A file such as `big.vm` with `guest=mola cpus=4` starts one with four.
8. **You can manage it from your computer.** Type `ssh` on the Pi to see the address and host key fingerprint for [SSH and SFTP](machines.md#use-ssh-and-sftp). Try `ssh root@192.168.1.20 guests` with the actual address.
9. **Power, heat and the fan are right.** See the [short list](#power-button-temperature-and-fan) for them.

| What you see | What to try |
| --- | --- |
| No picture and no blinking light | The firmware did not start the kernel. Write the card again. On a Pi 5, update its [bootloader](https://www.raspberrypi.com/documentation/computers/raspberry-pi.html#raspberry-pi-bootloader-configuration). |
| No picture, blinking light | Connect the monitor to HDMI0 before the power. The serial line has the same output. |
| `no SD card`, `SD card I/O failed` | Try another card. |
| `disk` says `DDR50, ... not faster: tuning failed` | The card did not get to 200 MHz at three starts in a row, and goes on with half the speed. The next start of the machine tries again. |
| `SD card: ... not faster: errors at 1.8 V` | The card went back to 50 MHz by itself and goes on. Note both lines of `disk`. |
| `SD card: the card does not answer` | Nothing is written any more. Disconnect the power, then try another card. |
| `ERROR: the disk returned other data than it got` | Stop using the card, and report both lines of `disk`. |
| `SD card without a partition for Capybara` | Write the image to the card. Copied files alone are not enough. |
| `PCIe  /` is the last line | The PCIe controller stops the board. Remove the adapter and report it. |
| `PCIe  /  nothing connected` with a drive | See [below](#use-an-nvme-drive-on-a-pi-5). |
| `no keyboard` | Type `keyboard` over the serial line or SSH for a list of all USB devices. Plug in a keyboard at any time. If it does not appear, plug a wired keyboard directly into another port. Some gaming keyboards need their BIOS mode. |
| `waiting for DHCP` | Check the cable, and that the router offers DHCP. `net` shows the link and the packets. Capybara keeps trying. |
| `Warning: too little voltage` | Use the [official power supply](#power-heat-and-the-fan) and its cable. |
| `Kernel panic` or `Kernel exception` | The board starts again after 5 seconds. Report the file `crash.log`, but [remove secrets from it](machines.md#after-an-error) first. To keep the message on the screen, type [`touch crash.stop`](machines.md#after-an-error). |
| `The kernel stopped without a message` | It hung and the watchdog reset the board, or the power was away for a moment. `crash.log` has the last lines before that. |

A [3.3 V serial adapter](https://www.raspberrypi.com/documentation/computers/configuration.html#configure-uarts) shows the same shell and takes input at 115200 baud, 8N1. The Pi 4 has the line on pins 8 and 10 of the header, the Pi 5 on the connector between the HDMI ports.

The Pi's own Wi-Fi, Bluetooth and audio do not work, see below for a [USB adapter](#wi-fi). Keyboards can have the US, UK, German or Swiss layout, see `keyboard`. A key that waits for the next one elsewhere, such as `^`, gives its character at once. Capybara's own shell takes only ASCII, so letters such as `ü` work in passwords and in guests.

The time comes [from the network](machines.md#set-the-clock). A Pi 4 has no clock that runs without power. Until a server answers, its time starts when the kernel was built, which is enough for most certificates. The same holds for a Pi 5 without a battery. After each good answer a Pi 5 sets its own clock, which keeps the time over a reboot, and with a battery also without power.

### Start a Pi 5 over USB

A Pi 5 can get Capybara from a computer, without a change to its card. This helps if the version on the card does not reach the network.

1. Build [`rpiboot`](https://github.com/raspberrypi/usbboot), and make a directory `start` with its `mass-storage-gadget64/bootfiles.bin` and a file `config.txt` that contains `boot_ramdisk=1`.
2. Run `go run ./cmd/usbimage build/pi/capybara-base start/boot.img`, then `rpiboot -d start`, which waits for the board.
3. Disconnect the Pi's power. Hold its power button, connect its USB-C port to the computer, and let go.

The files and volumes on the card are there as usual. [Upload an update over SFTP](machines.md#update-capybara) and type `reboot` to install it in the other slot on the card.

## Power, heat and the fan

**The button of a Pi 5** switches it off like the command `poweroff`: press it briefly and let go. This also works while a guest or a download has the console. A `disk test` ends first. Guests get no time to shut down, just like with `poweroff`, so end them first if they write to their disks. Another press starts the board again. Capybara ignores the button while it starts and for three seconds after that. If you hold the button for longer than about seven seconds, the board cuts the power without asking Capybara. Use that only if nothing else works.

`temp` shows the temperature, the fan and all warnings since the start. `ssh root@192.168.1.20 temp` does the same from another computer.

```text
capybara:/> temp
52.3 C
fan 29 %, 2130 rpm
too little voltage, last 4 min ago: use the official power supply with 27 W
```

- **A warning appears on the console** when the voltage is too low, or when the firmware slows the CPU down because of heat. It comes once, and again only after ten minutes without the problem. Nothing is switched off.
- **Too little voltage** can stop USB disks and NVMe drives and damage files. Use the official power supply, which has 27 W for the Pi 5 and 15 W for the Pi 4, and connect drives with a power supply of their own.
- **Too hot** means about 80 °C or more. Use a cooler and leave room for air.
- **The fan on the four-pin connector of a Pi 5** runs at full speed for three seconds at the start. Then it follows the temperature, with the steps of Raspberry Pi OS: 29 % from 50 °C, 49 % from 60 °C, 69 % from 67.5 °C and 98 % from 75 °C. It gets slower again 5 °C below each step. You need no fan, and `temp` then says `none found`.
- **When Capybara crashes, the fan goes to full speed.** The same happens as long as the file [`crash.stop`](machines.md#after-an-error) exists, since nothing would notice a hang then.
- A Pi 4 has no such button and no connector whose fan Capybara controls.

## Use an NVMe drive on a Pi 5

Capybara can keep its files and volumes on an NVMe drive at the [PCIe connector](https://www.raspberrypi.com/documentation/computers/raspberry-pi.html#raspberry-pi-connector-for-pcie) instead of the SD card. The rule is simple: **a drive that belongs to Capybara is its disk, and then the card only has the boot files.** Capybara never changes any other drive by itself, not even an empty one. The line `PCIe  /` at startup says what it found.

To use a drive, start from the card and type:

```text
disk                        all drives, their size and what they are used for
disk format nvme            makes an empty drive Capybara's disk
disk format nvme erase      ERASES THE DRIVE, if it is not empty
reboot
```

The command without `erase` shows what would be lost. The drive starts without files. Files and volumes on the card stay there, and come back when the drive is disconnected.

**To start without a card**, write the image of a card to the drive, for example with an adapter for USB and Raspberry Pi Imager. Capybara then finds its partition there and uses the rest of the drive for volumes. Loading the kernel from there is the job of the Pi's [bootloader](https://www.raspberrypi.com/documentation/computers/raspberry-pi.html#boot-from-pcie), which only looks at NVMe if its settings say so, such as `BOOT_ORDER=0xf416`. Nobody has tried this part yet, since the emulator has no bootloader. A drive that `disk format nvme` prepared has no boot files and always needs the card.

- The drive needs sectors of 512 bytes and has to be connected directly. Capybara does not look behind a PCIe switch, as on adapters for two drives.
- The connector runs at its official speed, one lane of PCIe 2.0.
- The bootloader detects an adapter that follows the HAT+ standard. Others may need `PCIE_PROBE=1` in its settings.
- Without a drive, looking for one takes 0.2 seconds of the start.

## Use USB disks

Sticks, card readers and drives in USB enclosures work on the USB ports of a Pi 4 and 5, including behind hubs. The faster ones belong in a blue USB 3 port. You can connect up to four at any time. The boot log shows the device and its mount path.

```text
USB disk usb: 119276 MiB, SanDisk Ultra, exFAT mounted at /mnt/SHARE
```

`usb` is the first discovery slot. The other slots are `usb2` through `usb4`. Their order can change between boots. Type `system disk` in [Zsh](host-shell.md) or `disk` in the Go console to match each slot to a model, capacity and USB port. A path such as `/dev/disk/by-path/usb-1-2.1` identifies a controller and a chain of ports. Use the path shown on your own board. A different stick plugged into the same socket gets the same path.

**Use the files already on a USB disk.** See [External disks](external-disks.md) for exFAT, NTFS, ext4 and APFS. Run `ls /mnt`, then `cd /mnt/SHARE` using the mount path for your disk. SFTP uses the same paths. Before disconnecting, finish transfers and run `disk unmount usb` in the Go console with the correct slot. On a physical Pi 5 with a WFS2 stick and a 2 TB exFAT drive attached together, Zsh and SFTP listed the same exFAT files. Write tests used disposable images in QEMU.

**Prepare a WFS2 disk for host files and volumes.** `disk format usb` prepares an empty disk. If it contains data the command shows what it found. **`disk format usb erase` destroys the contents of the whole disk.** Verify the hardware first. You can substitute the USB port path for `usb` in the format and label commands.

```text
disk
disk label usb archive
ls /mnt
cd /mnt/archive
mkdir notes
write notes/today hello
ls notes
df .
cd
volume create /mnt/archive/.volumes/backup 4096
write web.vm guest=mola disk=web disk=/mnt/archive/.volumes/backup
```

The name `archive` travels with the disk. To rename it, use `disk label /mnt/archive photos`. The label command also accepts the full path under `/mnt/by-uuid`. For a saved configuration that must survive a label change, use the [filesystem UUID](machines.md#choose-a-stable-disk-path). `mv` works within one disk. Keep `.vm` files in `/`. A secondary disk can supply `image=` as well as `disk=`. From another computer, [restore a backup](machines.md#back-up-and-restore-volumes) into a new volume such as `/mnt/archive/.volumes/web`.

**Give a guest the whole disk.** For an unprepared disk, `disk=/dev/disk/by-path/usb-1-2.1` in a guest configuration passes the disk in that socket, with all its partitions, to one guest. `disk=usb` also works for the current slot. If the host mounted any of its partitions, run `disk unmount usb` before starting the guest. For FAT, see [below](#read-an-exfat-or-fat-stick).

- **Before you pull a disk**, end the guests that use it. Capybara writes its own files at once, but Linux in a guest does so later.
- A disk that is pulled gives I/O errors to the guests that use it. Everything else goes on. After it is connected again, new guests can use it. A guest from before has to be started again.
- At startup, a guest with `autostart=on` waits a few seconds for its USB disks, and up to 15 for one that is still starting.
- USB disks may use logical sectors of 512, 1024, 2048 or 4096 bytes. The driver presents 512-byte sectors internally. A guest also sees 512-byte sectors, so keep partitioned 4Kn drives on the host.
- Capybara speaks the USB protocol that all disks know, Bulk-Only Transport. The faster UAS is not supported. Drives with both work, and the few that only know UAS get a message.
- A drive that reports write caching but cannot flush it stays read-only. A bridge that hides a volatile cache or ignores flushes can still lose acknowledged writes if you pull the plug.
- Of a card reader with several slots, only the first works.

If there is no partition of Capybara on the SD card, and no NVMe drive of Capybara, a USB disk of Capybara becomes the main disk. Its files then appear under `/` and its volumes accept short names. So the image of a card also works on a stick, if the [bootloader](https://www.raspberrypi.com/documentation/computers/raspberry-pi.html#BOOT_ORDER) starts from USB. The emulator cannot show that. The main disk has to stay connected. If it was pulled, connect it again and restart.

### Read an exFAT or FAT stick

For exFAT, try [the host shell](external-disks.md) first. To work with FAT, or to use Debian tools for exFAT, give the whole stick to the guest. Run `disk unmount usb` first if any partition appears under `/mnt`. Add a volume so that the tools stay installed.

```text
volume create data 4096
write files.vm guest=mola memory=1024 disk=data disk=usb
start files
attach 1
```

Then, in Debian:

```sh
grep vd /proc/partitions                         # the stick is the last disk, here vdc
apt-get update
apt-get install --no-install-recommends exfat-fuse fusefat
mkdir -p /mnt/stick
mount.exfat-fuse /dev/vdc1 /mnt/stick            # for exFAT
fusefat -o rw+ /dev/vdc1 /mnt/stick              # or for FAT
umount /mnt/stick                                # before you pull the stick
```

This was tried by hand on the emulated Pi 4, with the images of two sticks of 512 MB that a Mac had formatted. Debian read their files and wrote new ones. Afterwards the Mac found no errors, and the same data. The installation took some minutes there.

## Speed

For a mounted external USB filesystem, `disk test /mnt/SHARE 4` runs [sequential and random file transfers](external-disks.md#measure-throughput) and checks the data.

- The kernel asks the firmware for the fastest clock at startup. The firmware still slows down a board that gets too hot, so use a cooler.
- While the card is busy with one guest, the others and the shell go on. Only the program that reads or writes waits.
- Output for the screen and the serial line waits in a buffer. A guest that prints more than the line carries is slowed down, and nothing is lost.
- `disk` shows how the card runs, and `disk test` writes 64 MiB to a temporary volume, reads them back, compares them and prints the speed. `disk test 512` does it with 512 MiB. The shell and the network wait meanwhile.

| | Raspberry Pi 4 | Raspberry Pi 5 |
| --- | --- | --- |
| `disk` with a UHS card | `DDR50, 50 MHz, DMA` | `SDR104, 200 MHz, DMA` |
| Limit of the lines | 50 MB/s | 100 MB/s |
| `disk` with an older card | `High Speed, 50 MHz, DMA` | `High Speed, 50 MHz, DMA` |
| Limit of the lines | 25 MB/s | 25 MB/s |

These are the limits of the lines, not measurements. Requests have at most 64 KiB, so expect less, above all when writing.

**The faster modes are optional.** They need 1.8 V, and the host has to find the right moment to sample the data. If a step fails, or errors come up later, Capybara takes the card's power away for a moment, goes on at 50 MHz with 3.3 V and says so. `disk` shows the reason. It uses DMA only after a test at startup in which DMA and the CPU read the same data. Before a `reboot` or `poweroff`, the card goes back to 3.3 V for the firmware.

## Run and test without a board

`task run:pi4` boots the default card on QEMU's `raspi4b`, and `task run:pi4:base` the other one. Each keeps a copy of its card next to the image, for example `build/pi/capybara-base-run.img`. Delete the copy to start with a new card. `poweroff` ends QEMU.

QEMU has no Pi 5. `task run:pi5` and `task test:pi5` need a modified one, whose path is in `PI5_QEMU`. It can be built from these third-party sources (GPL-2.0-or-later):

1. [rpi5_machine](https://github.com/hatter6822/rpi5_machine) at `3548a769`, with its QEMU 11.1.1 submodule.
2. The base patches, RP1 model and QEMU patches in `os/emulator` of [ElixirSSI](https://github.com/jordanhubbard/ElixirSSI) at `49bf27f4`. Its `build-qemu.sh` shows the order. The script needs GNU tools, so on a Mac apply the patches by hand.
3. In `hw/misc/rp1.c`, `phy-addr` changed from 0 to 1. The Ethernet PHY has address 0 on a Compute Module 5 and 1 on a Pi 5.

On a Mac, configure it with `--disable-pvg --disable-nettle --disable-gnutls --disable-gcrypt`. Attach USB devices to one of the two controllers only: this QEMU aborts when both have a device of the same kind.

## Implementation and tests

The [image builder](../cmd/piimage) writes an MBR, a small partition that decides which version starts, [two partitions for versions](kernel.md#updates) of 110 MiB each, and Capybara's partition behind them. A guest that does not fit belongs [on the disk](machines.md#prepare-the-disk). `go run ./cmd/disk` reads and changes that partition in an image like any other disk of Capybara.

Both boards load the same `kernel8.img`. [The start code](../kernel/pi_arm64.s) moves its parts to where the kernel expects them and finds out which board it is on.

| Part | Raspberry Pi 4 | Raspberry Pi 5 |
| --- | --- | --- |
| [SD card](../kernel/sdhci_arm64.go) | EMMC2 | SDIO1 |
| [USB disks](../internal/usb/disk.go) | on any port | on any port |
| [NVMe](../kernel/nvme.go) | | behind the [PCIe connector](../kernel/nvme_arm64.go) |
| Ethernet | [GENET](../kernel/genet_arm64.go) | [Cadence GEM](../kernel/gem_arm64.go) in RP1 |
| [USB](../internal/usb) | VL805 behind [PCIe](../kernel/pcie_arm64.go) | the two controllers in RP1 |
| Serial line | PL011 on pins 14 and 15 | UART10 |
| [Temperature and voltage](../kernel/health_arm64.go) | the sensor in the chip, the firmware | the same |
| Power button, fan | | pin 20 of the chip, PWM1 in RP1 |

| Command | Coverage |
| --- | --- |
| `task test:pi4`, `task test:pi5` | Both cards, the first start, files after a reboot and a power loss, network, SSH, SFTP, Debian's files after a power loss, a guest with four CPUs, a container, USB keyboard and HDMI picture. USB disks: a foreign one, preparing it, files and volumes, a guest with a volume or with the whole disk, power loss, pulling the disk while a guest writes, and starting from one. On the Pi 5 also NVMe: a foreign drive, one that the shell formats, the image of a card, and other devices on the connector, the power button, and the steps of the fan. [Updates](#updates) that work, crash, hang, are damaged or lose power |
| `make PI_DISK=nvme PI_TESTS=TestStorage test-pi5` | The same test of Debian's files, and others by name, with an NVMe drive instead of the card. `PI_DISK=usb` uses a USB disk, on both boards |
| `go test ./...` | Image layout, updates with a loss of power at every write, presses and bounces of the button, steps of the fan, warnings, USB descriptors and reports, a USB disk that stalls, sends too little or is pulled in every phase of a command, text screen, network stack |
| `make test-pi5-shell` | USB and Ethernet drivers on QEMU's own machines, with the earlier shell below |

The emulators skip the firmware and do not model caches, the timing of the card and the USB controller's own firmware. For NVMe they also lack the electrical side of PCIe: the reference clock, the training of the link and the calibration of its resistors, which Capybara leaves to the firmware. For USB disks they have no hubs with USB 3, no real bus errors and no drive that takes seconds to start, so only the unit tests cover those. These are the most likely places for surprises on a board.

For the SD card, QEMU's Pi 4 has no DMA, and neither machine has a card for 1.8 V. The [faster ways](../kernel/sdfast_arm64.go) are therefore the part to watch on a board:

1. **`disk` shows the mode from the table above**, and no `errors`. If not, its reason and the second line, with the host's registers, tell where it stopped.
2. **`disk test 512` prints no error**, and `disk` still shows the same mode after it. Repeat it when the board is warm.
3. **`reboot` works several times**, also after disconnecting the power without `poweroff`. The firmware has to find the card again.
4. **On a Pi 4, note the last number of `disk`.** It ends in `10` on the first chips, whose DMA reaches only 1 GiB, and in `20` or more on later ones.

### Recovery

[The watchdog and the record of a crash](kernel.md#recovery) work on both emulated boards. QEMU has no firmware that could clear memory, and its Pi 4 does not report the watchdog as the reason for a reset. So check on a board:

1. **`crash panic` starts the board again after about 5 seconds**, and the next start shows the message. If it does not, the memory at `0x0b000000` did not survive. Linux keeps its own crash logs there ([`ramoops`](https://github.com/raspberrypi/linux/blob/HEAD/arch/arm/boot/dts/overlays/ramoops-overlay.dts)), so it should. The first Pi 4 (revision 1.0 and 1.1) resets its power supply during a reboot, which can lose it.
2. **`crash hang` starts the board again after about 15 seconds**, with `the watchdog reset the machine`.
3. **The card is found after both**, although the kernel did not switch it back to 3.3 V after a hang.
4. **`poweroff` keeps the board off**, for more than 15 seconds.

### Updates

QEMU has no firmware. The tests therefore read the card like the [documentation](https://www.raspberrypi.com/documentation/computers/config_txt.html#autoboot-txt) says that the firmware does, with [a model of it](../test/firmware/firmware.go), and start the kernel that it chooses. Only a board can show that the real one agrees. This needs a bootloader that knows `tryboot_a_b`:

| Board | Bootloader | Why |
| --- | --- | --- |
| Raspberry Pi 4 | From 2022-11-25 on | The first default release with it |
| Raspberry Pi 5 | From 2023-12-14 on | Earlier ones know it, but mix up the number of the partition after a reset |

`sudo rpi-eeprom-update` on Raspberry Pi OS shows the date and updates it. From 2025-08-13 on, the bootloader also tries the next partition if one has no boot files. On the first Pi 4 (revision 1.0 and 1.1), it keeps the flag for the trial in its EEPROM, which therefore must not be write-protected.

Do this once on a board that you can reach, before you rely on it:

1. **`update` shows the version and `slot A`.** If the disk that the machine started from is not there, the stamp in the kernel does not match the card.
2. **[Stage an update](machines.md#update-capybara) and reboot.** Reconnect over SSH. After a minute, `update --json` should show slot B and state `kept`. If it says `did not get as far as its kernel`, the firmware has ignored the flag. Update the bootloader. A Pi 4 has been [reported](https://github.com/raspberrypi/firmware/issues/2038) to miss the flag now and then, and then the same update works the next time.
3. **Disconnect the power during the minute of the trial.** The old version has to come back.
4. **Type `crash hang` during a trial.** The old version has to come back after about 15 seconds, and `update` says why.

For a machine that nobody can reach, also set `BOOT_WATCHDOG_TIMEOUT=60` in the [bootloader's settings](https://www.raspberrypi.com/documentation/computers/raspberry-pi.html#raspberry-pi-bootloader-configuration). It covers the time in which the firmware loads the kernel, which Capybara cannot watch.

### Power button, temperature and fan

The emulated Pi 5 has a button and a sensor, so tests press the one and heat the other. It has no fan. Its log only shows that the kernel writes the intended values to RP1. Both emulators always say that the voltage is right. The emulated Pi 5 also has the chip's first stepping, while boards of revision 1.1 and all with 2 GB have the later one (D0), whose button needs other registers. Go through this list on a Pi 5, with a cooler if you have one. It takes five minutes.

1. **The fan is loud for three seconds** when the kernel starts, then quiet or off.
2. **`temp` shows a temperature** between about 35 and 65 C without load, `fan` with a speed in rpm if it turns, and `no warnings since the start`. Below 50 °C it says `fan off`. If it says `none found` although there is a fan, the signal of its speed does not arrive.
3. **The fan follows the heat.** Start a guest with four CPUs as in the [first list](#first-start-on-a-board), and type `for i in 1 2 3 4; do while :; do :; done & done` in it. `temp` shows more degrees after a minute, and from 50 °C on the fan turns, faster at 60 °C. After `kill` it gets slower. If it is loud when `temp` says `off`, the direction of the signal is wrong.
4. **`crash panic` makes the fan loud at once**, until the next start.
5. **One short press on the button prints `Power button.` and `Powering off.`**, and the green light goes out. Try it at the shell, and in a guest. The fan must stop too. If it does not, update the [bootloader](https://www.raspberrypi.com/documentation/computers/raspberry-pi.html#raspberry-pi-bootloader-configuration).
6. **The next press starts the board, and it stays on.** Press twice quickly, as if you were impatient. It must still stay on.
7. **A weak power supply gives the warning**, if you have one, such as that of an old phone. Try this without a drive. A `volume` or a file could be damaged.

If the button does nothing, report the board's revision, which Raspberry Pi OS shows in `/proc/cpuinfo`. On a Pi 4, only steps 2 and 7 apply.

### Addresses of guests

For [guests with their own address](machines.md#give-a-guest-its-own-address), QEMU's Pi 4 accepts frames for every MAC. Only a board can show that the list of addresses in GENET works. DHCP does not show it, as its answers are broadcasts. If such a guest on a Pi 4 has an address but nobody reaches it, or Capybara itself is out of reach while the guest runs, suspect this list.

### The earlier shell

`make pi5-shell` builds a small shell for the Pi 5 only, with files in RAM, no guests and no `wget`. If USB fails on a board, `make pi5-usb` builds a variant that keeps printing the USB counters on the screen. Both run on one CPU and share the USB, Ethernet and shell code with the main kernel.

## USB-C

Build with `PI_USB_C=on` to use the USB-C port as a host for a keyboard or disk. The board and device need separate power. Cases such as the Waveshare PocketTerm35 have their keyboard there. The port has [a controller of its own](../kernel/dwc2_arm64.go), for USB 2 only. A slow device, such as most keyboards, does not work behind a fast hub at this port. The keyboard of a PocketTerm35 with a Pi 5 works, and disks in the emulated Pi 4.

`keyboard` lists all USB devices with their IDs and what they are used for. With the driver enabled, the last line shows the state of the USB-C port. Run `make test-pi4 PI_USB_C=on PI_TESTS=TestBoardTypeC` to exercise keyboard hotplug and disk reads and writes in QEMU.

## Wi-Fi

Build with `PI_WIFI=on` for an RTL8188CU USB adapter such as the Edimax EW-7811Un (`7392:7811`). The EW-7811Un V2 uses a different chip and is unsupported. With a compatible adapter and no Ethernet cable, first-boot setup offers a network before the management password. Press Enter to skip Wi-Fi and run `wifi join` later at the local management prompt. On an image with Zsh, press Ctrl-] to reach that prompt.

| Command | Effect |
|---|---|
| `wifi` | Shows the network, the signal or the problem |
| `wifi scan` | Scans locally and interrupts the Wi-Fi connection. SSH and `system wifi scan` show the last results |
| `wifi join [NAME]` | Locally choose a network and enter its password. Names can include spaces |
| `wifi forget` | Locally leave the network and remove its saved key |

- Networks need WPA2 with a password (CCMP), or no protection. WPA3 alone, WEP and company logins do not work. The adapter only has 2.4 GHz, and the driver uses the rates of 802.11b and g, up to 54 Mbit/s.
- Capybara saves the network name and a derived key in `/etc/wifi.key`. Anyone with the card can use this key to join the network.
- A network cable goes first. Wi-Fi begins five seconds after there is none, with the Ethernet address of the Pi.
- Guests with an [address of their own](machines.md#give-a-guest-its-own-address) need the cable, as access points accept only one address for each adapter.

The [driver](../internal/wifi/rtl8188/rtl8188.go) follows the one from OpenBSD, and [the station](../internal/wifi/station.go) handles encryption. To try the driver on a Mac or Linux PC, install the libusb development files and `pkg-config`, connect the adapter and run `go run -tags libusb ./tools/wifi scan`. Only this host utility needs libusb.
