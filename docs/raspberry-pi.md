# Capybara on Raspberry Pi

You can use the shell with a monitor and an ordinary wired USB keyboard. For networking, connect the Pi’s Ethernet port to a router that provides DHCP. You can leave Ethernet unplugged and use the shell offline. No serial cable is needed.

On a physical **Pi 2 Model B v1.1**, the test image booted, accepted input from a paired Logi Bolt keyboard, obtained a DHCP address, answered pings and ran `net` and `usb` over the wired LAN console. The Pi 5 still needs its first hardware boot.

Both Pi 2 builds use [full-speed USB](https://github.com/rsta2/circle/blob/master/doc/cmdline.txt) at 12 Mbps. Ethernet shares this bus, which limits its throughput. This mode avoids the split transactions that failed with the Bolt receiver on the high-speed hub. If the controller cannot find the Ethernet adapter during boot, it retries at high speed before starting the network.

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

**Files live in RAM until the next boot.** The shell cannot change the SD card. This standalone image has no Wi-Fi, Bluetooth, SSH, `wget`, Linux guest, Roomette or Wingman CLI.

## Check a Logi Bolt keyboard

`keyboard detected` means the Pi found the receiver’s USB keyboard interface. Type `usb` on the local or remote console to check that keys are arriving. The counters reset when you unplug the receiver.

The [keyboard driver](../internal/usb/keyboard.go) checks the keyboard report descriptor. A matching receiver prints `Logi Bolt 046d:c548  endpoint 81  16-byte bitmap`. Other layouts use the [USB HID boot keyboard format](https://www.usb.org/sites/default/files/hid1_11.pdf#page=69). Use the channel already paired with the receiver. Capybara cannot pair wireless devices.

### If you cannot type

The optional **USB test image automatically starts the plain-text LAN console** when it first obtains an address. Use it only on a trusted network. Build it with `make pi2-usb` or `make pi5-usb` and select the corresponding full image in Imager.

| Board | USB test image |
| --- | --- |
| Pi 2 | `build/pi2-usb/capybara-pi2-usb.img` |
| Pi 5 | `build/pi5-usb/capybara-pi5-usb.img` |

With the current Pi 2 boot files, you can switch to the test image by replacing just `kernel7.img` with `build/pi2-usb/kernel7.img`. Copy `build/pi2/kernel7.img` back to return to the standard image.

1. Connect HDMI, the Bolt receiver and Ethernet. Look for `DWC2    full speed` on the Pi 2. Tap `a`, `b` and `c` separately. Press Ctrl-U to clear the line.
2. The test image prints USB counters on HDMI about five seconds after startup or keyboard attachment. Once DHCP succeeds, use the displayed `nc` command and code from your Mac. Run `usb` again after releasing the keys.
3. Look for three more `presses`, `keys down 0` and increasing `IRQ` reports. `Input   control` means a backup read supplied a key press. The driver keeps polling the interrupt endpoint and suppresses auto-repeat from backup reads. If typing fails, capture the bus speed, receiver ID, input mode, report size and errors. Omit the connection code from shared photos.

The test image tries to start the console on every boot. Type `remote off` on the Pi to close it until the next boot. The standard image leaves it off until you enable it.

## Connect from a Mac

On the normal images, remote access starts **off**. Connect the Pi to your router with Ethernet. Your Mac can use Wi-Fi or Ethernet on the same IPv4 subnet. No serial adapter or extra software is needed.

1. At the Pi’s local `capybara>` prompt, type `net`. Once Ethernet is ready, type `remote on`.
2. The Pi prints a command and a six-digit code. Run the command in Terminal on the Mac, using the address from your Pi. For example, if your Pi shows `192.168.1.42`, run `nc 192.168.1.42 2323`.
3. At `Code:`, type the six digits and press Enter within 30 seconds. At `capybara>`, try `help`, `net` or `write note Hello from Mac`. On the Pi, `cat note` reads the same file. Each console keeps its own command line.
4. Type `exit` on the Mac to disconnect. On the Pi, `remote` shows the current address, code and connected client. `remote off` disconnects the client and closes the listener.

Only one client can connect at a time. The Pi disconnects an idle client after 15 minutes. The code remains valid for reconnecting until you turn the console off, the Pi loses its link or DHCP lease, or you reboot.

**Use only on a trusted LAN.** The [console](../kernel/pi/remote.go) uses plain TCP port 2323. The code comes from the board timer and is predictable. The code, commands and output all travel in clear text. Anyone who connects with the code can read and change files in RAM. Keep the port off the internet.

For scripts, send the code as the first line, then one command per line, ending with `exit`. Use printable ASCII with LF, CR or CRLF line endings. Commands can be up to 1,024 bytes. The server sends a prompt after each command and leaves input echo and editing to the client.

To try this without a board, run `make run-pi2 PI_REMOTE_PORT=2323`. Type `remote on` at the emulated Pi prompt. In another terminal on the same Mac, use `nc 127.0.0.1 2323` and enter the displayed code. The [QEMU port forward](https://www.qemu.org/docs/master/system/invocation.html) listens on loopback only. Omit `PI_REMOTE_PORT` to run without forwarding.

## Troubleshooting

| What you see | What to try |
| --- | --- |
| `no keyboard detected` | Plug a simple wired keyboard directly into another port and allow a second for detection. Some gaming keyboards have a BIOS or boot mode. |
| `waiting for link` | Allow a few seconds for negotiation. Check the cable and router port. Type `net` again. |
| `waiting for DHCP` | Check that the router offers DHCP. The Pi retries in the background. After a cable change it requests a fresh address. |
| `Ethernet unavailable` or USB errors | Take a photo of the startup lines, including device and error counts. On Pi 5 keep [`pciex4_reset=0`](https://www.raspberrypi.com/documentation/computers/config_txt.html#pciex4_reset) so the kernel can use the bootloader’s onboard PCIe link. |
| No prompt in `nc` | On the Pi, check `remote` for the address and any active client. Check that both devices are on the same subnet and that the router allows clients to communicate. To reset the console, type `remote off` and then `remote on` on the Pi. |
| Blank display | Connect the monitor before power-on and check the input. Once Capybara starts, two repeating ACT flashes mean the filesystem test passed and three mean it failed. Firmware flashes before kernel startup have separate meanings. On Pi 5 keep [`os_check=0`](https://www.raspberrypi.com/documentation/computers/config_txt.html#os_check) in `config.txt`. |

An optional [3.3 V serial adapter](https://www.raspberrypi.com/documentation/computers/configuration.html#configure-uarts) lets another computer display the same shell and send keystrokes. Use 115200 baud, 8 data bits, no parity, one stop bit and no flow control. On the Pi 2, connect pin 8 (TX) to adapter RX, pin 10 (RX) to adapter TX and pin 6 to ground. Leave the power wire disconnected. The Pi 5 uses the dedicated three-pin UART connector between the HDMI ports. A [Raspberry Pi Debug Probe](https://www.raspberrypi.com/documentation/microcontrollers/debug-probe.html) has a matching cable.

## Implementation and tests

The [board code](../kernel/pi) runs on one core and shares the [shell](../internal/shell), [WFS1](../internal/fs), [USB device code](../internal/usb) and [IPv4 stack](../internal/netstack). The Pi 2 uses DWC2, its onboard high-speed hub and the [LAN9514](https://www.microchip.com/en-us/product/lan9514). The Pi 5 uses the two xHCI controllers and Cadence GEM on [RP1](https://www.raspberrypi.com/documentation/computers/io-controllers.html). The [board device tree](https://github.com/raspberrypi/linux/blob/rpi-6.18.y/arch/arm64/boot/dts/broadcom/bcm2712-rpi-5-b.dts) documents the wiring.

The [image builder](../cmd/piimage) creates an MBR and a FAT32 partition. It also writes the boot files under `build/pi2/boot/` or `build/pi5/boot/`. The first Pi 2 build downloads four files from [a pinned firmware revision](https://github.com/raspberrypi/firmware/tree/12eeaa12865869b07db760f4bbb7507ec6f1976c/boot) and verifies their SHA-256 hashes. Rebuilds reuse verified files. For an offline build, set `PI_FIRMWARE` to a directory containing that revision’s `bootcode.bin`, `start.elf`, `fixup.dat` and `LICENCE.broadcom`. The Pi 5 uses its EEPROM.

| Command | Coverage |
| --- | --- |
| `go test ./...` | Image layout, firmware checks, RAM disk, USB descriptors, HID boot and Logi Bolt reports, control transfer recovery, LAN9514 frames, DHCP leases, TCP listeners, DNS decoding and RP1 memory ranges |
| `make run-pi2` | Interactive Pi 2 kernel in QEMU. Type in the terminal and press Ctrl-A then X to quit. |
| `make test-pi2` | Standard and USB test kernels on `raspi2b`, with serial input, USB presses, releases and reconnection, CDC-ECM Ethernet, DHCP, gateway ping and the remote console in both startup modes |
| `make test-pi5` | Builds the Pi 5 image. Separate test machines exercise ARM64 startup on `raspi3b`, xHCI on `virt` and GEM on `xlnx-zcu102`. Each runs the remote console test. |

[QEMU’s Raspberry Pi models](https://www.qemu.org/docs/master/system/arm/raspi.html) do not include the Pi 5. These tests bypass the firmware. Real boards are needed to verify the complete boot path, USB timing, physical Ethernet links, HDMI modes, ACT LED and UART wiring.
