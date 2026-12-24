# Capybara on Raspberry Pi 5

You can use the shell with a monitor and an ordinary wired USB keyboard. For networking, connect the Pi’s Ethernet port to a router that provides DHCP. You can leave Ethernet unplugged and use the shell offline. No serial cable is needed.

**This image has not booted on a physical Pi 5 yet.** Its parts are [tested in QEMU](#implementation-and-tests), which has no Pi 5, and on an [emulated Pi 5](#emulated-pi-5) from a modified QEMU.

## Try it without a board

Run `make run-pi5` or `task run:pi5`. It needs `qemu-system-aarch64`. Type in the terminal, and press Ctrl-A then X to quit. This is the same shell with the Pi 5’s USB driver, on QEMU’s `virt` machine with a USB keyboard and USB Ethernet. It has no HDMI output.

## Build a card

From the project root, use Go 1.26 or later and GNU Make. `make pi5` or `task build:pi5` builds a 64 MiB image, `build/pi5/capybara-pi5.img`. The build leaves removable drives alone.

1. In [Raspberry Pi Imager](https://www.raspberrypi.com/documentation/computers/imager.html), choose **Use custom** and open the image. Select a spare microSD, verify the destination and skip OS customisation. **Writing the image erases that card.**
2. Eject the card and insert it with the Pi powered off. Connect the monitor to [micro-HDMI on HDMI0](https://www.raspberrypi.com/documentation/computers/getting-started.html#connect-a-display), the keyboard to a USB-A port and the network cable to the Ethernet port. Power the Pi through its normal power port.

To update a card, copy the files from `build/pi5/boot/` to its root, replacing the old ones.

## Try the shell

Look for **PASS**, **keyboard detected (US)** and `capybara>`. PASS covers the filesystem self-test. The USB and Ethernet lines report separate results. Type these commands one at a time and press Enter after each one.

```text
help
write note Hello
cat note
net
ping gateway
nslookup example.com
```

- `cat note` should print `Hello`. Try Up to recall the last command, Backspace to correct a typo, Ctrl-U to clear a line and Ctrl-C to cancel a line.
- `net` shows the Ethernet address, DHCP status and packet counters. Once connected, it also shows the IPv4 address, subnet mask, gateway and DNS server.
- `ping gateway` sends one echo request to the router. You can also use an IPv4 address or a hostname. `nslookup` asks the configured DNS server for an IPv4 address. Some routers ignore pings.
- You can plug in or reconnect a keyboard at the prompt. Use one standard USB HID boot keyboard or a paired Logi Bolt receiver. The layout is US ASCII. Hubs and Ethernet adapters should be present at boot.

**Files live in RAM until the next boot.** The shell cannot change the SD card. This standalone image has no Wi-Fi, Bluetooth, remote access, `wget`, Linux guest, Roomette or Wingman CLI.

## Check a Logi Bolt keyboard

`keyboard detected` means the Pi found the receiver’s USB keyboard interface. Type `usb` to check that keys are arriving. The counters reset when you unplug the receiver.

The [keyboard driver](../internal/usb/keyboard.go) checks the keyboard report descriptor. A matching receiver prints `Logi Bolt 046d:c548  endpoint 81  16-byte bitmap`. Other layouts use the [USB HID boot keyboard format](https://www.usb.org/sites/default/files/hid1_11.pdf#page=69). Use the channel already paired with the receiver. Capybara cannot pair wireless devices.

### If you cannot type

The optional **USB test image prints the USB counters on HDMI by itself**. Build it with `make pi5-usb` and select `build/pi5-usb/capybara-pi5-usb.img` in Imager. On a card that already works, you can replace just `kernel8.img` with `build/pi5-usb/kernel8.img`.

1. Connect HDMI and the Bolt receiver. Tap `a`, `b` and `c` separately. Press Ctrl-U to clear the line.
2. The counters appear about five seconds after startup or keyboard attachment. Reconnect the receiver to see them again.
3. Look for three more `presses`, `keys down 0` and increasing `IRQ` reports. `Input   control` means a backup read supplied a key press. The driver keeps polling the interrupt endpoint and suppresses auto-repeat from backup reads. If typing fails, capture the receiver ID, input mode, report size and errors.

## Troubleshooting

| What you see | What to try |
| --- | --- |
| `no keyboard detected` | Plug a simple wired keyboard directly into another port and allow a second for detection. Some gaming keyboards have a BIOS or boot mode. |
| `waiting for link` | Allow a few seconds for negotiation. Check the cable and router port. Type `net` again. |
| `waiting for DHCP` | Check that the router offers DHCP. The Pi retries in the background. After a cable change it requests a fresh address. |
| `Ethernet unavailable` or USB errors | Take a photo of the startup lines, including device and error counts. Keep [`pciex4_reset=0`](https://www.raspberrypi.com/documentation/computers/config_txt.html#pciex4_reset) so the kernel can use the bootloader’s onboard PCIe link. |
| Blank display | Connect the monitor before power-on and check the input. Once Capybara starts, two repeating ACT flashes mean the filesystem test passed and three mean it failed. Firmware flashes before kernel startup have separate meanings. Keep [`os_check=0`](https://www.raspberrypi.com/documentation/computers/config_txt.html#os_check) in `config.txt`. |

An optional [3.3 V serial adapter](https://www.raspberrypi.com/documentation/computers/configuration.html#configure-uarts) lets another computer display the same shell and send keystrokes. Use 115200 baud, 8 data bits, no parity, one stop bit and no flow control. The Pi 5 uses the dedicated three-pin UART connector between the HDMI ports. A [Raspberry Pi Debug Probe](https://www.raspberrypi.com/documentation/microcontrollers/debug-probe.html) has a matching cable.

## Implementation and tests

The [board code](../kernel/pi) runs on one core and shares the [shell](../internal/shell), [WFS1](../internal/fs), [USB device code](../internal/usb) and [IPv4 stack](../internal/netstack). It uses the two xHCI controllers and Cadence GEM on [RP1](https://www.raspberrypi.com/documentation/computers/io-controllers.html). The [board device tree](https://github.com/raspberrypi/linux/blob/rpi-6.18.y/arch/arm64/boot/dts/broadcom/bcm2712-rpi-5-b.dts) documents the wiring.

The [image builder](../cmd/piimage) creates an MBR and a FAT32 partition. It also writes the boot files under `build/pi5/boot/`. The Pi 5 has its firmware in an EEPROM, so the card holds only the kernel, its configuration and a license notice.

| Command | Coverage |
| --- | --- |
| `go test ./...` | Image layout, RAM disk, USB descriptors, HID boot and Logi Bolt reports, control transfer recovery, USB Ethernet frames, DHCP leases, TCP listeners, DNS decoding and RP1 memory ranges |
| `make run-pi5` | Interactive shell in QEMU |
| `make test-pi5` | Builds the image, then runs three test machines: `raspi3b` for ARM64 startup, the raw image and the firmware framebuffer, `virt` for xHCI with a keyboard and Ethernet, in the standard and the USB test build, and `xlnx-zcu102` for GEM Ethernet. |

[QEMU’s Raspberry Pi models](https://www.qemu.org/docs/master/system/arm/raspi.html) do not include the Pi 5. These tests bypass the firmware. A real board is needed to verify the complete boot path, the PCIe state the firmware leaves, USB timing, physical Ethernet links, HDMI modes, ACT LED and UART wiring.

### Emulated Pi 5

`PI5_QEMU` names a QEMU with a `raspi5b` machine. With it, `make run-pi5 PI5_QEMU=<path>` runs the Pi 5’s own `kernel8.img`, and `make test-pi5 PI5_QEMU=<path>` also tests it: UART10, the framebuffer, PCIe, and RP1’s USB and Ethernet.

Such a QEMU can be built from these third-party sources (GPL-2.0-or-later):

1. [rpi5_machine](https://github.com/hatter6822/rpi5_machine) at `3548a769`, with its QEMU 11.1.1 submodule.
2. The base patches, RP1 model and QEMU patches in `os/emulator` of [ElixirSSI](https://github.com/jordanhubbard/ElixirSSI) at `49bf27f4`. Its `build-qemu.sh` shows the order. The script needs GNU tools, so on a Mac apply the patches by hand.
3. In `hw/misc/rp1.c`, `phy-addr` changed from 0 to 1. The Ethernet PHY has address 0 on a Compute Module 5 and 1 on a Pi 5.

The PCIe state at startup is that project’s assumption about the firmware, not a dump from a board. Attach USB devices to one of the two controllers only: this QEMU aborts when both have a device of the same kind.
