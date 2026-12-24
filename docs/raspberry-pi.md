# Capybara on a Raspberry Pi 4 or 5

The same kernel as on QEMU runs from an SD card, with files, volumes, Linux guests on several CPUs, networking and [remote management](machines.md#manage-from-another-computer). One card works in both boards.

**No physical board has booted these cards yet.** They pass their [tests](#implementation-and-tests) on an emulated Pi 4 and Pi 5. Start with the [checklist](#first-start-on-a-board).

## Choose and build a card

`task build:pi` builds three images. It needs Go 1.26 or later and GNU Make, and downloads the Pi 4's firmware once. The guests need the checkouts `../roomette` and `../mola`.

| Image | Content |
| --- | --- |
| `build/pi/capybara-base.img` | The shell. `capy image` can add guests later |
| `build/pi/capybara-roomette.img` | Also Linux with BusyBox, as the command `roomette` |
| `build/pi/capybara-debian.img` | Also Linux with Debian, as the command `debian` |

`make pi-base` builds only the first and needs neither checkout.

1. In [Raspberry Pi Imager](https://www.raspberrypi.com/documentation/computers/imager.html), choose **Use custom** and open the image. Select a spare card, verify the destination and skip OS customisation. **Writing the image erases that card.**
2. Insert the card with the Pi powered off. Connect a monitor to [HDMI0](https://www.raspberrypi.com/documentation/computers/getting-started.html#connect-a-display), a wired USB keyboard and a network cable to a router with DHCP. Then connect the power.

You need a board with at least 2 GB of RAM. The models with 1 GB show nothing, because the kernel is above the first GiB. The first start turns the rest of the card into space for volumes.

**To update a card and keep its files and volumes**, copy the content of the folder with the image's name, such as `build/pi/capybara-debian/`, over the files on the card. A computer shows them as the drive `CAPYBARA`.

## First start on a board

The screen and the serial line should show this, with other numbers:

```text
Raspberry Pi 5  /  8 GiB  /  2400 MHz

Capybara OS  /  arm64
PCIe  /  nothing connected
SD card  /  WFS2 mounted, first start, volumes 29530 MiB, free 29530
2 USB devices, keyboard (US layout), presses 0
Ethernet  /  192.168.1.20
Type help for commands.
```

Go through these steps in order. If one fails, the output up to there says the most, so take a photo.

1. **The green light blinks once a second.** The kernel runs, even if the screen stays dark.
2. **The banner is complete.** Each line reports its part on its own: PCIe on a Pi 5, SD card, USB, Ethernet.
3. **Files stay.** Type `write note hello`, then `reboot`, then `cat note`. The second start must not say `first start`.
4. **The network works.** Type `net`, `ping gateway` and `wget http://example.com`. `date` shows the right time and `a time server`.
5. **The card is fast and correct.** Type `disk`, then `disk test`. See [Speed](#speed) for what to expect.
6. **A guest runs.** Type `roomette` or `debian`, depending on the card. Ctrl-T returns to the shell.
7. **All CPUs work.** `ps` shows the guest's CPUs, and `nproc` in the guest counts them. A file such as `big.vm` with `guest=debian cpus=4` starts one with four.
8. **`capy` works.** Type `api on` and `api` on the Pi, then use the address [on your computer](machines.md#manage-from-another-computer).

| What you see | What to try |
| --- | --- |
| No picture and no blinking light | The firmware did not start the kernel. Write the card again. On a Pi 5, update its [bootloader](https://www.raspberrypi.com/documentation/computers/raspberry-pi.html#raspberry-pi-bootloader-configuration). |
| No picture, blinking light | Connect the monitor to HDMI0 before the power. The serial line has the same output. |
| `no SD card`, `SD card I/O failed` | Try another card. |
| `SD card: ... not faster: errors at 1.8 V` | The card went back to 50 MHz by itself and goes on. Note both lines of `disk`. |
| `SD card: the card does not answer` | Nothing is written any more. Disconnect the power, then try another card. |
| `ERROR: the disk returned other data than it got` | Stop using the card, and report both lines of `disk`. |
| `SD card without a partition for Capybara` | Write the image to the card. Copied files alone are not enough. |
| `PCIe  /` is the last line | The PCIe controller stops the board. Remove the adapter and report it. |
| `PCIe  /  nothing connected` with a drive | See [below](#use-an-nvme-drive-on-a-pi-5). |
| `no keyboard` | Plug a wired keyboard directly into another port. Some gaming keyboards need their BIOS mode. |
| `waiting for DHCP` | Check the cable, and that the router offers DHCP. `net` shows the link and the packets. Capybara keeps trying. |
| `Kernel panic` or `Kernel exception` | The board starts again after 5 seconds. Report the file `crash.log`, but [remove secrets from it](machines.md#after-an-error) first. To keep the message on the screen, type [`touch crash.stop`](machines.md#after-an-error). |
| `The kernel stopped without a message` | It hung and the watchdog reset the board, or the power was away for a moment. `crash.log` has the last lines before that. |

A [3.3 V serial adapter](https://www.raspberrypi.com/documentation/computers/configuration.html#configure-uarts) shows the same shell and takes input at 115200 baud, 8N1. The Pi 4 has the line on pins 8 and 10 of the header, the Pi 5 on the connector between the HDMI ports.

There is no Wi-Fi, Bluetooth, audio or USB storage. Keys follow the US layout.

The time comes [from the network](machines.md#set-the-clock). A Pi 4 has no clock that runs without power. Until a server answers, its time starts when the kernel was built, which is enough for most certificates. The same holds for a Pi 5 without a battery. After each good answer a Pi 5 sets its own clock, which keeps the time over a reboot, and with a battery also without power.

## Use an NVMe drive on a Pi 5

Capybara can keep its files and volumes on an NVMe drive at the [PCIe connector](https://www.raspberrypi.com/documentation/computers/raspberry-pi.html#raspberry-pi-connector-for-pcie) instead of the SD card. The rule is simple: **a drive that belongs to Capybara is its disk, and then the card only has the boot files.** Capybara never changes any other drive by itself, not even an empty one. The line `PCIe  /` at startup says what it found.

To use a drive, start from the card and type:

```text
nvme                        size, and whether the drive is in use
nvme format                 ERASES THE DRIVE and makes it Capybara's disk
reboot
```

The drive starts empty. Files and volumes on the card stay there, and come back when the drive is disconnected.

**To start without a card**, write the image of a card to the drive, for example with an adapter for USB and Raspberry Pi Imager. Capybara then finds its partition there and uses the rest of the drive for volumes. Loading the kernel from there is the job of the Pi's [bootloader](https://www.raspberrypi.com/documentation/computers/raspberry-pi.html#boot-from-pcie), which only looks at NVMe if its settings say so, such as `BOOT_ORDER=0xf416`. Nobody has tried this part yet, since the emulator has no bootloader. A drive that `nvme format` prepared has no boot files and always needs the card.

- The drive needs sectors of 512 bytes and has to be connected directly. Capybara does not look behind a PCIe switch, as on adapters for two drives.
- The connector runs at its official speed, one lane of PCIe 2.0.
- The bootloader detects an adapter that follows the HAT+ standard. Others may need `PCIE_PROBE=1` in its settings.
- Without a drive, looking for one takes 0.2 seconds of the start.

## Speed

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

`task run:pi4` boots the base card on QEMU's `raspi4b`, and `task run:pi4:debian` the one with Debian. Each keeps a copy of its card next to the image, for example `build/pi/capybara-base-run.img`. Delete the copy to start with a new card. `poweroff` ends QEMU.

QEMU has no Pi 5. `task run:pi5` and `task test:pi5` need a modified one, whose path is in `PI5_QEMU`. It can be built from these third-party sources (GPL-2.0-or-later):

1. [rpi5_machine](https://github.com/hatter6822/rpi5_machine) at `3548a769`, with its QEMU 11.1.1 submodule.
2. The base patches, RP1 model and QEMU patches in `os/emulator` of [ElixirSSI](https://github.com/jordanhubbard/ElixirSSI) at `49bf27f4`. Its `build-qemu.sh` shows the order. The script needs GNU tools, so on a Mac apply the patches by hand.
3. In `hw/misc/rp1.c`, `phy-addr` changed from 0 to 1. The Ethernet PHY has address 0 on a Compute Module 5 and 1 on a Pi 5.

On a Mac, configure it with `--disable-pvg --disable-nettle --disable-gnutls --disable-gcrypt`. Attach USB devices to one of the two controllers only: this QEMU aborts when both have a device of the same kind.

## Implementation and tests

The [image builder](../cmd/piimage) writes an MBR, a FAT32 partition of 256 MiB with the boot files, and Capybara's partition behind it. `go run ./cmd/disk` reads and changes that partition in an image like any other disk of Capybara.

Both boards load the same `kernel8.img`. [The start code](../kernel/pi_arm64.s) moves its parts to where the kernel expects them and finds out which board it is on.

| Part | Raspberry Pi 4 | Raspberry Pi 5 |
| --- | --- | --- |
| [SD card](../kernel/sdhci_arm64.go) | EMMC2 | SDIO1 |
| [NVMe](../kernel/nvme.go) | | behind the [PCIe connector](../kernel/nvme_arm64.go) |
| Ethernet | [GENET](../kernel/genet_arm64.go) | [Cadence GEM](../kernel/gem_arm64.go) in RP1 |
| [USB](../internal/usb) | VL805 behind [PCIe](../kernel/pcie_arm64.go) | the two controllers in RP1 |
| Serial line | PL011 on pins 14 and 15 | UART10 |

| Command | Coverage |
| --- | --- |
| `task test:pi4`, `task test:pi5` | All three cards, the first start, files after a reboot and a power loss, network, `capy`, Debian's files after a power loss, a guest with four CPUs, USB keyboard and HDMI picture. On the Pi 5 also NVMe: a foreign drive, one that the shell formats, the image of a card, and other devices on the connector |
| `make PI_DISK=nvme PI_TESTS=TestStorage test-pi5` | The same test of Debian's files, and others by name, with an NVMe drive instead of the card |
| `go test ./...` | Image layout, USB descriptors and reports, text screen, network stack |
| `make test-pi5-shell` | USB and Ethernet drivers on QEMU's own machines, with the earlier shell below |

The emulators skip the firmware and do not model caches, the timing of the card and the USB controller's own firmware. For NVMe they also lack the electrical side of PCIe: the reference clock, the training of the link and the calibration of its resistors, which Capybara leaves to the firmware. These are the most likely places for surprises on a board.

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

A card with a guest of more than about 165 MiB overwrites the record, because the firmware loads the file with the kernel and this guest there. Such a guest belongs [on the disk](machines.md#prepare-the-disk).

### The earlier shell

`make pi5-shell` builds a small shell for the Pi 5 only, with files in RAM, no guests and no `wget`. If USB fails on a board, `make pi5-usb` builds a variant that keeps printing the USB counters on the screen. Both run on one CPU and share the USB, Ethernet and shell code with the main kernel.
