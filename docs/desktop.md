# Desktop

**Experimental.** A small desktop runs as an ordinary Linux program on Capybara: a Wayland compositor with a bar and a launcher, a terminal, and the [Scout](https://github.com/adrianliechti/scout) browser. It uses the screen, keyboard and mouse of the machine, a VNC viewer, or both.

```sh
make run-desktop                                   # QEMU, ARM64
make run-desktop ARCH=amd64 PLATFORM=pc            # a PC with USB devices
make run-desktop DESKTOP_WINDOW=vnc=:1 DESKTOP_SCREEN=1920x1080
make run-desktop DESKTOP_GPU=on                    # ARM64 and x86-64, drawn by the GPU
```

The first start creates `build/desktop/disk.img`. The desktop starts by itself and covers the question for a password. Answer it on the serial console, or press Ctrl-Alt-F1 for the console on the screen and Ctrl-Alt-F2 to return. A machine with a USB keyboard first asks for its layout. Later starts keep the disk. `make desktop-disk` makes a new one with the current programs and **discards the files in the old one**.

## On a Raspberry Pi 5

`make desktop-card` builds `build/pi/capybara-desktop.img`, the [base card](raspberry-pi.md#choose-and-build-a-card) with the desktop on it. It needs a card of at least 2 GB and takes the whole card for volumes. Connect a monitor to HDMI0 before the power, and a USB keyboard and mouse.

To add the desktop to a Pi that runs Capybara already, build it with `make desktop`. Then send the program, its files and the configuration.

```sh
make desktop
ssh -T root@HOST "image import desktop $(wc -c < build/desktop/compositor)" < build/desktop/compositor
ssh -T root@HOST "volume import desktop-files $(wc -c < build/desktop/files.img)" < build/desktop/files.img
echo 'put desktop/files/desktop.vm /desktop.vm' | sftp -b - root@HOST
ssh root@HOST start desktop
```

## On a PC

`make desktop-pc` builds `build/amd64/capybara-pc-desktop.img`, a disk for a [PC with UEFI](machines.md#run-on-a-pc) with the desktop on it. It works from a USB stick and from the PC's own drive, NVMe or SATA, of 2 GB or more. The first start takes the rest of it for volumes.

```sh
make desktop-pc
sudo dd if=build/amd64/capybara-pc-desktop.img of=/dev/DEVICE bs=4M conv=fsync   # erases DEVICE
```

balenaEtcher and Rufus, in its DD mode, write the same file. Then:

1. Turn Secure Boot off in the firmware's setup, for Capybara has no signature that the PC knows. On a ThinkCentre, F1 opens the setup and F12 the choice of a drive. If BitLocker protects a Windows on the PC, have its recovery key at hand, because it can ask for that after this change.
2. Connect the monitor before the power, and a USB keyboard and mouse. The dongle of a wireless one is fine, such as Logi Bolt. There is no Bluetooth.
3. Choose the stick as the drive to start from.

**From a stick, Capybara leaves the drives in the PC alone**, unless one of them belongs to Capybara already. That one then becomes the [main disk](machines.md#disks-of-a-pc), without the desktop from the stick. For the PC's own drive, write the image to it from another system, such as a Linux on a stick. This erases the drive.

The picture is the one of the firmware, and the CPU draws it. The loader asks for the size that the monitor likes best, up to 2560x1600 dots. On a 4K monitor this is 2560x1440.

If the PC does not start the desktop, a photo of the screen helps most. After `Capybara OS` in the picture, Ctrl-Alt-F1 shows the console with its messages.

## Use

| Key | Action |
| --- | --- |
| Super, Super-Space or Alt-Space | Open the launcher. Type a part of a name and press Enter |
| Alt-Tab, Super-Tab | Next window, with Shift the one before |
| Super-Left, Super-Right | Put a window on half of the screen |
| Super-Up, Super-Down | Maximize and restore, or minimize |
| Super-Q, Alt-F4 | Close a window |
| Ctrl-Alt-F1 | Show the console of Capybara |
| Ctrl-Alt-F2 | Go back to the desktop |

The launcher lists the `.desktop` files in `/usr/share/applications`. A new program needs its executable in `/bin` of the volume `desktop-files` and such a file.

`desktop.vm` holds the settings. Add `arg=-keymap arg=ch` for a keyboard that is not American (`us`, `gb`, `de`, `ch` or `fr`), and `arg=-scale arg=2` for large pixels. With `arg=-renderer arg=software` the CPU draws even if there is a GPU.

### VNC

VNC is one more output. It shows the same picture beside the monitor, or alone on a machine without one. Beyond the machine itself it needs a password, in a file of the volume.

```text
arg=-output arg=drm,vnc arg=-vnc arg=:5900 arg=-vnc-password-file arg=/etc/vnc-password forward=5900:5900
```

The first output decides the size. With `arg=-output arg=vnc` the viewer or `-size` does. **VNC does not encrypt.** Its password protects from casual visitors only and has at most eight characters. Leave out `forward` and use an [SSH tunnel](machines.md#use-ssh-and-sftp) where others can listen.

## What belongs where

| Part | Has | Knows nothing of |
| --- | --- | --- |
| Capybara's kernel | The hardware: displays, keyboards, mice. It offers them with Linux's own interfaces, [listed below](#interfaces-of-the-kernel) | Windows, Wayland, fonts, VNC |
| [`desktop/`](../desktop) | The compositor, the launcher, a [client library](#write-a-program) and thin programs around Terminal and Scout. A Go module of its own, that uses nothing of Capybara. It also runs on Linux, and could move to its own repository | Hardware |
| [Terminal](https://github.com/adrianliechti/terminal), [Scout](https://github.com/adrianliechti/scout) | Emulation of a terminal and the engine of a browser | Which desktop shows them |
| [Roomette](https://github.com/adrianliechti/roomette) | Nothing yet. It could pass the windows of a Linux guest on to the desktop, over vsock | |

So new hardware needs a driver in the kernel and no change to the desktop. A new way to show the desktop, over a network for example, is an output in user space, where a mistake cannot take the machine with it. For the same reason VNC is not in the kernel: it reads what strangers send.

### Add a driver to the kernel

| For | Call | Examples |
| --- | --- | --- |
| A display whose memory it reads by itself | `pixels.start(base, width, height, pitch)` | The firmware's picture on a [Pi](../kernel/console_pi_arm64.go) and a PC |
| A display that wants to be told | The same, and set `pixels.card` to something with `show(pixels, first, last)`, which sends these lines | [VirtIO-GPU](../kernel/gpu.go) |
| A GPU for programs | Set `cards.gpu` to a [`programGPU`](../kernel/gpu3d.go), which has the name and the calls of its driver in Linux | [VirtIO-GPU with 3D](../kernel/gpu3d.go) |
| Keys | `keyChanged(usage, down)` with the usage of USB, under the kernel's lock | [USB](../internal/usb/hid.go), [PS/2](../internal/usb/ps2.go), [VirtIO](../kernel/virtio_input.go) |
| Mice, touchpads, tablets | `pointed(event)` with a movement or a place, buttons and wheel | [USB](../internal/usb/pointer.go), [VirtIO](../kernel/virtio_input.go) |

The console, `/dev/dri/card0` and `/dev/input` then work with it. A screen of the desktop implements [`output.Screen`](../desktop/output/output.go), and a source of input calls its `Handler`.

## Interfaces of the kernel

A native guest gets the devices with [`display=on`](machines.md#describe-a-guest). Without it they do not exist. While such a program has the screen, the keyboard is for it alone. When it ends or crashes, the console takes the screen back. The serial console works all the time.

| Path or call | Implemented | Not implemented |
| --- | --- | --- |
| `/dev/dri/card0` | [DRM and KMS](https://docs.kernel.org/gpu/drm-kms.html) with one screen in its present mode, dumb buffers with 32 bits per pixel, mapping, `ADDFB`, `ADDFB2`, `SETCRTC`, `PAGE_FLIP` with events at 60 Hz, `DIRTYFB`, one master | Other modes, atomic requests, planes, cursors, PRIME |
| `/dev/dri/renderD128`, also the calls on `card0` | The GPU alone, without the screen. Calls of the `virtio_gpu` driver: `GETPARAM`, `GET_CAPS`, `RESOURCE_CREATE`, `RESOURCE_INFO`, `MAP`, `EXECBUFFER`, `TRANSFER_TO_HOST`, `TRANSFER_FROM_HOST`, `WAIT`. A buffer of the GPU can be on the screen without a copy | Fences as files, sync objects, blobs, `CONTEXT_INIT` |
| `/dev/input/event0` to `event2` | One keyboard, one mouse and one tablet, which stand for all real ones: capabilities, state of keys and axes, `EVIOCGRAB`, monotonic time | LEDs, repetition by the kernel, touch screens |
| `memfd_create` | Shared mappings, seals, passing with `SCM_RIGHTS` | Huge pages, executable mappings |
| `/dev/ptmx`, `/dev/pts` | Pseudo-terminals with line editing, sizes, foreground groups and hangup | Packet mode |

One USB keyboard works at a time, as on the console. A PS/2 mouse, such as a laptop's touchpad, has no driver. The directories `/dev/dri` and `/dev/input` cannot be listed, so a program has to open the devices by name.

`make test-desktop-abi` checks these interfaces and takes the part of the monitor and the keyboard. `make test-desktop-gpu` checks the GPU.

## Write a program

The compositor speaks Wayland with `xdg-shell`, shared memory, the clipboard, server-side decorations, viewports and cursor shapes. Statically linked Wayland programs for Linux are candidates. Toolkits that need a GPU, D-Bus or X11 will not start.

For Go, [`desktop/window`](../desktop/window) opens windows and [`desktop/canvas`](../desktop/canvas) draws in them:

```go
app, err := window.Connect()
if err != nil {
	log.Fatal(err)
}
w := app.NewWindow(window.Options{Title: "Hello", Width: 400, Height: 200})
w.OnDraw = func(m *canvas.Image) []image.Rectangle {
	m.Fill(m.Bounds(), canvas.RGB(0x23262b))
	return nil // everything is new
}
log.Fatal(app.Run())
```

## Rendering

[`render.Renderer`](../desktop/render/render.go) puts the pictures of the windows together. There are two, and the desktop takes the GPU if it finds one that it knows.

| Renderer | How |
| --- | --- |
| `Software` | The CPU redraws what has changed, and the kernel copies only those lines to the display |
| `GPU` | The windows are textures. The GPU draws what has changed into one of two pictures, and the display shows that memory itself. Only VNC and screenshots copy it back |

[`GPU`](../desktop/render/gpu.go) has what is the same for all of them. A kind of GPU adds a `gpuDriver`, and the kernel a driver behind `/dev/dri`:

| GPU | Desktop | Kernel | State |
| --- | --- | --- | --- |
| QEMU's, VirtIO-GPU with 3D | [Commands and shaders of virgl](../desktop/render/virgl.go), with Mesa's headers as the reference | [Passes them on](../kernel/gpu3d.go). Each program has a context of its own, and QEMU checks the commands | Works on ARM64 and x86-64 |

`make run-desktop DESKTOP_GPU=on` needs a QEMU with virglrenderer, as Linux distributions have it. The programs in the windows still draw with the CPU. Other programs for this driver, such as those with Mesa, have not been tried.

## State

| | |
| --- | --- |
| Tested in QEMU | ARM64 and x86-64 with VirtIO devices. A PC with the picture of its UEFI firmware, and a USB or PS/2 keyboard, USB mouse and tablet |
| Tried on an [emulated Pi 5](raspberry-pi.md#run-and-test-without-a-board) | The card starts the desktop by itself. Terminal and Scout work with a USB keyboard, mouse and tablet behind a hub. This is no automatic test. Keys typed 15 ms apart got lost while programs started, but none at 50 ms. Whether a board does the same is open |
| Tried by hand in QEMU | The desktop on the GPU: launcher, Terminal, Scout, moving windows, the console and back. Forms, links and going back in Scout, and copying both ways between a page and the terminal |
| Known problem | Scout 0.3.6 copies a selection that lies in a single piece of text, but does not highlight it |
| Tried by hand on an emulated PC | The image of `make desktop-pc` from a USB stick beside a foreign NVMe drive, which stayed as it was, and from NVMe. Monitors of 1366x768 to 3840x2160 |
| Not tried yet | **A physical Pi 5 or PC** |
