# Play DOOM

The original Linux DOOM 1.10 engine runs in a [native process](native.md) on Capybara. It renders each frame, processes input and plays sound effects from your game data. The browser provides the screen, speakers, keyboard and mouse. The serial shell stays available for managing the machine.

## Start a game

In addition to the [QEMU build requirements](../README.md#requirements), you need `patch`, Zig with `zig cc` (tested with 0.14.1), a local [id Software DOOM checkout](https://github.com/id-Software/DOOM/tree/a77dfb96cb91780ca334d0d4cfd86957558007e0) and an IWAD from your copy of the game. `DOOM_SRC` points to the directory that contains `linuxdoom-1.10`.

```sh
make doom DOOM_SRC=/path/to/DOOM IWAD=/path/to/doom1.wad
```

Open [http://127.0.0.1:8182/](http://127.0.0.1:8182/) once Capybara starts `doom`. The game starts even while the serial shell is asking for a password. Press Enter in the browser to open the menu, then select **New Game**, an episode if prompted, and a difficulty.

For repeated runs, put the original source in `.doom/linuxdoom-1.10/` and the IWAD in `.doom/doom1.wad`. The build also looks for the engine in `../doom/`. Both `.doom/` and WAD files are ignored by Git. With those defaults, these commands start the game.

```sh
task run:doom
task run:amd64:doom
make doom IWAD=.doom/doom2.wad DOOM_PORT=8183
```

Run one command at a time or use different disks and host ports. QEMU forwards the chosen port on the host's loopback interface to port 8182 in Capybara. Use one browser tab per game. The display and input are shared by anyone who connects to that port.

## Controls

| Action | Input |
| --- | --- |
| Select or confirm | Enter |
| Menu | Esc |
| Move forward or back | W or S, up or down arrow |
| Strafe | A or D |
| Turn | Left or right arrow, or move the captured mouse |
| Run | Hold Shift |
| Fire | Ctrl, F or left mouse button |
| Use a door or switch | Space or E |
| Switch weapon | Number keys |
| Automap | Tab |
| Save or load | F2 or F3 |
| Enter a cheat | Backtick or the **`>_`** button, then Enter |

Click the screen to capture the mouse. Esc releases it. The first interaction enables sound effects. The toolbar also controls pause, sound and full screen. Switching away from the tab pauses the display.

During a level, try `iddqd` for god mode, `idkfa` for weapons, ammo, armor and keys, or `idclip` to walk through walls. You can type a code directly during play. Opening the cheat field first pauses play so the letters won't move your character or fire a weapon. Esc cancels entry.

## Save and stop

Use F2 to save before leaving. Closing the tab pauses the game and leaves QEMU running. In the QEMU terminal, press Enter to skip the first password prompt if needed. At `capybara>`, type `poweroff` to shut down. If you quit from the DOOM menu, `start doom` starts the application again. Use `log doom` to read its output.

Each architecture and IWAD name gets a dedicated disk, such as `.doom/arm64/doom1.img`. Keep the adjacent `.inputs` file with it. Rebuilding with changed inputs recreates the boot disk and copies the private `game` volume forward, including saved games. Keep unrelated files on your normal Capybara disk. `make clean` leaves the game disks in place.

To back up the game volume with QEMU stopped, choose a new destination name and run

```sh
build/disk export .doom/arm64/doom1.img game backup.img
```

The backup includes your IWAD. Keep it private.

## Build and test

- `make doom-elf` copies the C sources to the build directory, applies [the porting patch](../guest/doom/linuxdoom.patch) and builds one static executable with the [platform code](../guest/doom/) and embedded browser files. The original checkout stays unchanged. The engine's license is in [id Software's LICENSE.TXT](https://github.com/id-Software/DOOM/blob/a77dfb96cb91780ca334d0d4cfd86957558007e0/LICENSE.TXT).
- `make doom-image` prepares the disk and installs [doom.vm](../guest/doom/doom.vm) for autostart. `make doom` also boots it.
- `make test-doom` boots a temporary disk, starts a level, checks input, the automap, sound and cheats, saves, reboots and reloads. Pass the same `DOOM_SRC` and `IWAD` as for play. Add `ARCH=amd64` to any of these commands to target x86-64.

The default C compiler is Zig targeting Linux with musl. A project-local `.doom/ziglang/zig` takes precedence over `zig` on PATH. To use another static musl toolchain, set `DOOM_CC`, for example `DOOM_CC=aarch64-linux-musl-gcc` for ARM64.

The engine produces a 320 × 200 indexed image with a 256-color palette at up to 35 frames per second. The browser shows it at 4:3. Each request sends the controls and receives the next frame plus stereo samples. With no requests the engine waits. This port supports single-player games and sound effects. Music and multiplayer are unavailable.
