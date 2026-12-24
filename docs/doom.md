# Play DOOM

The original Linux DOOM 1.10 engine runs as a [native Capybara application](native.md#local-display-and-input). The game uses the local display and keyboard. It works offline and needs neither Roomette nor a Linux guest.

## Start a game in QEMU

In addition to the [QEMU build requirements](../README.md#requirements), you need `patch`, Zig with `zig cc` (tested with 0.14.1), a local [id Software DOOM checkout](https://github.com/id-Software/DOOM/tree/a77dfb96cb91780ca334d0d4cfd86957558007e0) and an IWAD from your copy of the game. `DOOM_SRC` points to the directory containing `linuxdoom-1.10`.

```sh
make doom DOOM_SRC=/path/to/DOOM IWAD=/path/to/doom1.wad
```

Press Enter in the QEMU window. Select **New Game**, an episode if prompted, and a difficulty. Capybara starts the game even while the serial terminal is asking for a password.

For repeated runs, put the original source in `.doom/linuxdoom-1.10/` and your game data in `.doom/doom1.wad` or `.doom/doom2.wad`. The build also looks for the engine in `../doom/`. Both `.doom/` and WAD files are ignored by Git.

```sh
task run:doom
task run:amd64:doom
make doom IWAD=.doom/doom2.wad
make doom NETWORK=off QEMU_AUDIO=none
```

Use one command at a time per disk. QEMU needs the VirtIO GPU, keyboard and mouse devices. The window defaults to Cocoa on macOS and GTK elsewhere. Set `QEMU_DISPLAY=sdl` for a QEMU build with SDL. If QEMU offers VirtIO sound and a host audio driver, the game plays effects from the IWAD. `QEMU_AUDIO=none` disables the device. Music and multiplayer are unavailable.

## Controls

| Action | Input |
| --- | --- |
| Select or confirm | Enter |
| Menu | Esc |
| Move forward or back | W or S, up or down arrow |
| Strafe | A or D |
| Turn | Left or right arrow, or move the mouse |
| Run | Hold Shift |
| Fire | Ctrl, F or left mouse button |
| Use a door or switch | Space or E |
| Switch weapon | Number keys |
| Automap | Tab |
| Save or load | F2 or F3 |
| Enter a cheat | Backtick, type the code, then Enter |
| Quit to Capybara | F10, then Y |

The local controls use physical key positions. Click inside the QEMU window to capture the mouse. Use QEMU's release shortcut to return it to the host. A keyboard alone is enough to play.

During a level, try `iddqd` for god mode, `idkfa` for weapons, ammo, armor and keys, or `idclip` to walk through walls in DOOM II. You can type codes directly during play. Opening the cheat field first pauses the game so the letters won't move your character or fire a weapon. Backspace edits and Esc cancels.

## Raspberry Pi 4 and 5

```sh
make pi-doom IWAD=.doom/doom1.wad
make pi-doom IWAD=.doom/doom2.wad
```

Each command builds a separate 512 MiB SD image in `build/pi/`, named `capybara-doom1.img` or `capybara-doom2.img`. Either image targets both boards. It includes the [base card](raspberry-pi.md#choose-and-build-a-card), the ARM64 executable, your IWAD and the autostart configuration. The first build downloads the pinned Pi firmware. Use the default `ARCH=arm64` and `NETWORK=on` for the base card. Gameplay requires no network connection.

**Only the SD images in `build/pi/` include the Pi boot partitions.** The QEMU game disks in `.doom/` contain application data. Both kinds contain your IWAD and must stay private.

Follow the [board instructions](raspberry-pi.md#choose-and-build-a-card) with a spare SD card and a board with at least 2 GB of RAM. Writing an image erases the destination card. Connect HDMI0 and a wired USB keyboard before power-on. A separate USB boot mouse is optional. The game should take the screen automatically. The Pi build uses the firmware framebuffer and USB input. It has no audio driver yet.

The SD images have passed tests on emulated Pi 4 and Pi 5 machines using [a model of the firmware](../test/firmware/). On a physical 16 GB Pi 5, DOOM started after a network update, opened the local display and ran alongside a Debian guest. The dedicated SD images still need a fresh boot test on physical hardware.

### Install on an existing Pi

Use a kernel with [local display support](native.md#local-display-and-input). If the Pi needs a [kernel update](machines.md#update-capybara), shut down running guests cleanly first. The update reboots the board. Once you're [logged in with `capy`](machines.md#use-the-command-line), check `build/capy run volume` and `build/capy run ls` for names already in use. For a first install with the names below free, run these commands from the worktree.

```sh
make pi-doom IWAD=.doom/doom1.wad
stage=$(mktemp -d build/doom-upload.XXXXXX)
build/disk export build/pi/capybara-doom1.img game "$stage/game.img"
build/capy image doom-engine build/doom.elf
build/capy import doom-data "$stage/game.img"
build/capy run write doom.vm guest=native image=doom-engine files=doom-data display=on autostart=on
build/capy start doom
build/capy logs doom
```

Look for `DOOM ready on local display` and press Enter on the Pi's keyboard. Set `autostart=off` for manual starts. To update just the engine, upload the new executable under a fresh image name and change `image=` in `doom.vm`. Keep `files=doom-data` to retain your IWAD and saves. The change takes effect the next time you start the game.

## Save and stop

Press F2 to save. F10 and Y return to the text console. Ctrl-] stops a stuck local application. Answer the setup questions if this is the first boot. At `capybara>`, use `start doom` to play again, `log doom` to read its output, or `poweroff` to shut down. The serial terminal stays available during play.

Each architecture and IWAD has a dedicated disk. For example, ARM64 uses `.doom/arm64/doom1-local.img` for the shareware game. Keep the adjacent `.inputs` file with a disk. Rebuilding with changed inputs copies the private `game` volume forward, including saved games. Keep unrelated files on your normal Capybara disk. `make clean` leaves `.doom/` in place and removes the generated SD images under `build/`.

To back up a game volume, stop QEMU, choose a new destination name and run

```sh
build/disk export .doom/arm64/doom1-local.img game backup.img
```

The backup includes your IWAD. Keep it private.

## Build and test

- `make doom-elf` copies the C sources to the build directory, applies [the porting patch](../guest/doom/linuxdoom.patch) and builds a static executable with the [platform code](../guest/doom/). The original source stays unchanged. See [id Software's license](https://github.com/id-Software/DOOM/blob/a77dfb96cb91780ca334d0d4cfd86957558007e0/LICENSE.TXT).
- `make doom-image` prepares a local game disk and installs [doom.vm](../guest/doom/doom.vm). `make doom` also boots it.
- `make test-doom` boots a temporary disk and checks the title, a level, the automap, cheats, mouse input, firing, sound when available and saving. It returns to the shell, shuts down from the keyboard, then boots again to load the save. Add `ARCH=amd64` for x86-64. With a version 1.9 IWAD, add `TEST_DOOM_DEMO=1` to wait for the first demo before opening the menu.
- `make test-doom-pi4` and `make test-doom-pi5 PI5_QEMU=/path/to/qemu-system-aarch64` test the SD build with HDMI and USB devices. The Pi 5 needs [a QEMU build with the board model](raspberry-pi.md#implementation-and-tests).
- `make test` checks display ownership, input routing and cleanup with a small [test application](../test/native/display.go). It needs no DOOM source or game data.

Zig targets Linux with musl. A project-local `.doom/ziglang/zig` takes precedence over `zig` on PATH. To use another static musl toolchain, set `DOOM_CC`, for example `DOOM_CC=aarch64-linux-musl-gcc`.

The engine produces 320 × 200 indexed frames with a 256-color palette at up to 35 frames per second. The [local frontend](../guest/doom/local.go) corrects the aspect ratio to 320 × 240 square pixels. The kernel scales and centers those pixels on the selected screen.
