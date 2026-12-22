# Capybara on Raspberry Pi

You can use the shell with a monitor and an ordinary wired USB keyboard. For networking, connect the Pi’s Ethernet port to a router that provides DHCP. You can leave Ethernet unplugged and use the shell offline. No serial cable is needed.

The original Pi 2 Model B v1.1 preview booted on hardware. **USB and Ethernet on both boards still need hardware testing.** The Pi 5 image also needs its first hardware boot.

## Update a working Pi 2 card

1. Power down the Pi. Insert the microSD in your computer and back up `kernel7.img` and `config.txt` from the card.
2. Copy **both** files from `build/pi2/boot/` to the root of the card, replacing the old versions. You can delete the old `run.txt`. The firmware still needs `config.txt`, and Capybara now goes directly to the prompt.
3. Eject the card, put it back in the Pi, connect HDMI, keyboard and Ethernet, then turn on the Pi.

## Build a new card

From the project root, use Go 1.26 or later and GNU Make. Each command builds a 64 MiB image under `build/`. The build leaves removable drives alone.

| Board | Make | Task | Image |
| --- | --- | --- | --- |
| Pi 2 Model B v1.1 (ARMv7) | `make pi2` | `task build:pi2` | `build/pi2/capybara-pi2.img` |
| Pi 5 (ARM64) | `make pi5` | `task build:pi5` | `build/pi5/capybara-pi5.img` |

1. In [Raspberry Pi Imager](https://www.raspberrypi.com/documentation/computers/imager.html), choose **Use custom** and open the image for your board. Select a spare microSD, verify the destination and skip OS customisation. **Writing the image erases that card.**
2. Eject the card and insert it with the Pi powered off. Use full-size HDMI on the Pi 2 or [micro-HDMI on HDMI0](https://www.raspberrypi.com/documentation/computers/getting-started.html#connect-a-display) on the Pi 5. Connect the keyboard to a USB-A port and the network cable to the Ethernet port. Power the Pi through its normal power port.

The Pi 2 v1.1 needs a microSD to start. For the optional [USB handoff](https://www.raspberrypi.com/documentation/computers/raspberry-pi.html#special-bootcode-bin-only-boot-mode), put only `bootcode.bin` on a FAT32 microSD and copy the remaining files from `build/pi2/boot/` to a FAT32 USB stick. Keep the microSD inserted. In this setup, replace the kernel and configuration on the stick when updating.

## Try the shell

Look for **PASS**, **keyboard ready (US)** and `capybara>`. PASS covers the filesystem self-test. The USB and Ethernet lines report separate results. Type these commands one at a time and press Enter after each one.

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
- You can plug in or reconnect a keyboard at the prompt. Use one standard USB HID boot keyboard. The layout is US ASCII. Hubs and Ethernet adapters should be present at boot.

**Files live in RAM until the next boot.** The shell cannot change the SD card. This standalone image has no Wi-Fi, Bluetooth, SSH, remote shell, `wget`, Linux guest, Roomette or Wingman CLI.

## Troubleshooting

| What you see | What to try |
| --- | --- |
| `no keyboard detected` | Plug a simple wired keyboard directly into another port and allow a second for detection. Some gaming keyboards have a BIOS or boot mode. |
| `waiting for link` | Allow a few seconds for negotiation. Check the cable and router port. Type `net` again. |
| `waiting for DHCP` | Check that the router offers DHCP. The Pi retries in the background. After a cable change it requests a fresh address. |
| `Ethernet unavailable` or USB errors | Take a photo of the startup lines, including device and error counts. On Pi 5 keep [`pciex4_reset=0`](https://www.raspberrypi.com/documentation/computers/config_txt.html#pciex4_reset) so the kernel can use the bootloader’s onboard PCIe link. |
| Blank display | Connect the monitor before power-on and check the input. Once Capybara starts, two repeating ACT flashes mean the filesystem test passed and three mean it failed. Firmware flashes before kernel startup have separate meanings. On Pi 5 keep [`os_check=0`](https://www.raspberrypi.com/documentation/computers/config_txt.html#os_check) in `config.txt`. |

An optional [3.3 V serial adapter](https://www.raspberrypi.com/documentation/computers/configuration.html#configure-uarts) lets another computer display the same shell and send keystrokes. Use 115200 baud, 8 data bits, no parity, one stop bit and no flow control. On the Pi 2, connect pin 8 (TX) to adapter RX, pin 10 (RX) to adapter TX and pin 6 to ground. Leave the power wire disconnected. The Pi 5 uses the dedicated three-pin UART connector between the HDMI ports. A [Raspberry Pi Debug Probe](https://www.raspberrypi.com/documentation/microcontrollers/debug-probe.html) has a matching cable.

## Implementation and tests

The [board code](../kernel/pi) runs on one core and shares the [shell](../internal/shell), [WFS1](../internal/fs), [USB device code](../internal/usb) and [IPv4 stack](../internal/netstack). The Pi 2 uses DWC2, its onboard high-speed hub and the [LAN9514](https://www.microchip.com/en-us/product/lan9514). The Pi 5 uses the two xHCI controllers and Cadence GEM on [RP1](https://www.raspberrypi.com/documentation/computers/io-controllers.html). The [board device tree](https://github.com/raspberrypi/linux/blob/rpi-6.18.y/arch/arm64/boot/dts/broadcom/bcm2712-rpi-5-b.dts) documents the wiring.

The [image builder](../cmd/piimage) creates an MBR and a FAT32 partition. It also writes the boot files under `build/pi2/boot/` or `build/pi5/boot/`. The first Pi 2 build downloads four files from [a pinned firmware revision](https://github.com/raspberrypi/firmware/tree/12eeaa12865869b07db760f4bbb7507ec6f1976c/boot) and verifies their SHA-256 hashes. Rebuilds reuse verified files. For an offline build, set `PI_FIRMWARE` to a directory containing that revision’s `bootcode.bin`, `start.elf`, `fixup.dat` and `LICENCE.broadcom`. The Pi 5 uses its EEPROM.

| Command | Coverage |
| --- | --- |
| `go test ./...` | Image layout, firmware checks, RAM disk, USB descriptors and keyboard reports, LAN9514 frames, DHCP leases, DNS decoding and RP1 memory ranges |
| `make run-pi2` | Interactive Pi 2 kernel in QEMU. Type in the terminal and press Ctrl-A then X to quit. |
| `make test-pi2` | Pi 2 kernel on `raspi2b`, with serial input, USB key presses and reconnection, CDC-ECM Ethernet, DHCP and gateway ping |
| `make test-pi5` | Builds the Pi 5 image. Separate test machines exercise ARM64 startup on `raspi3b`, xHCI on `virt` and GEM on `xlnx-zcu102`. |

[QEMU’s Raspberry Pi models](https://www.qemu.org/docs/master/system/arm/raspi.html) do not include the Pi 5. These tests bypass the firmware. Real boards are needed to verify the complete boot path, USB timing, physical Ethernet links, HDMI modes, ACT LED and UART wiring.
