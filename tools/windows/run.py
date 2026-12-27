"""Boot Windows from the ARM64 Setup DVD or the installed disk, or attach a viewer."""

import argparse
import socket
import struct
import subprocess
import sys
import threading
import time
import zlib
from pathlib import Path


def boot_from_disk(config, volumes, choice):
    """Select a boot source without sending a key to an installed guest."""
    args = config.split()
    if not any(a == "arg=-accel" and b == "arg=kvm" for a, b in zip(args, args[1:])):
        raise ValueError("Old VMM. Use make windows-upgrade with WINDOWS_SOURCE set to "
                         "this disk and WINDOWS_DISK set to a new file.")
    if "disk=setup" not in args:
        if choice == "dvd":
            raise ValueError("This machine has no Setup DVD.")
        return True
    if choice != "auto":
        return choice == "disk"
    # An empty WFS2 volume has no allocated chunks. Once Windows starts
    # writing the disk, leave the boot order to its UEFI boot manager.
    for line in volumes.splitlines():
        fields = line.split()
        if len(fields) >= 6 and fields[:2] == ["disk", "windows"]:
            return int(fields[4]) != 0
    raise ValueError("Missing Windows disk volume.")


def installed(machine, choice):
    config = subprocess.check_output(["build/disk", "cat", machine, "windows.vm"], text=True)
    volumes = subprocess.check_output(["build/disk", "volumes", machine], text=True)
    return boot_from_disk(config, volumes, choice)


def read(stream, count):
    data = stream.read(count)
    if len(data) != count:
        raise ConnectionError("VNC disconnected")
    return data


def connect(vm, port, deadline):
    # The outer port is listening before Capybara and its native VMM start.
    while (vm is None or vm.poll() is None) and time.monotonic() < deadline:
        try:
            sock = socket.create_connection(("127.0.0.1", port), timeout=2)
        except OSError:
            time.sleep(0.25)
            continue
        try:
            with sock.makefile("rb") as stream:
                if read(stream, 12) != b"RFB 003.008\n":
                    raise ValueError("expected RFB 3.8")
                sock.sendall(b"RFB 003.008\n")
                if 1 not in read(stream, read(stream, 1)[0]):
                    raise ValueError("unexpected VNC security type")
                sock.sendall(b"\x01")
                if read(stream, 4) != bytes(4):
                    raise ValueError("VNC handshake failed")
                sock.sendall(b"\x01")  # Shared display.
                width, height, length = struct.unpack(">HH16xI", read(stream, 24))
                if length > 100 or read(stream, length) != b"QEMU (Capybara-Windows)":
                    raise ValueError("unexpected VNC display")
                if (width, height) == (640, 480):
                    raise ConnectionError("waiting for the UEFI framebuffer")
                if (width, height) != (800, 600):
                    raise ValueError(f"unexpected firmware display {width}x{height}")
                # Uncompressed 32-bit pixels in little-endian BGRX order.
                sock.sendall(struct.pack(">B3xBBBBHHHBBB3x", 0, 32, 24, 0, 1, 255, 255, 255, 16, 8, 0))
                sock.sendall(struct.pack(">BxHi", 2, 1, 0))
            sock.settimeout(10)
            return sock
        except OSError:
            sock.close()
            time.sleep(0.25)
        except Exception:
            sock.close()
            raise
    raise RuntimeError("the guest VNC console did not start")


def frame(sock, stream):
    sock.sendall(struct.pack(">BBHHHH", 3, 0, 0, 0, 800, 600))
    message = read(stream, 1)
    while message == b"\x02":  # Bell.
        message = read(stream, 1)
    if message != b"\x00":
        raise ValueError("unexpected VNC message")
    count, = struct.unpack(">xH", read(stream, 3))
    buf = bytearray(800 * 600 * 4)
    for _ in range(count):
        x, y, w, h, enc = struct.unpack(">HHHHi", read(stream, 12))
        if enc or x + w > 800 or y + h > 600:
            raise ValueError("invalid VNC rectangle")
        for row in range(y, y + h):
            start = (row * 800 + x) * 4
            buf[start:start + 4*w] = read(stream, 4*w)
    return buf


def save_png(path, buf):
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))

    rgb = bytearray(800 * 600 * 3)
    for i in range(3):
        rgb[i::3] = buf[2-i::4]
    lines = b"".join(b"\0" + rgb[i:i + 2400] for i in range(0, len(rgb), 2400))
    header = struct.pack(">IIBBBBB", 800, 600, 8, 2, 0, 0, 0)
    path.write_bytes(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", header)
                     + chunk(b"IDAT", zlib.compress(lines)) + chunk(b"IEND", b""))


def display(sock, viewer):
    # The AppKit client starts at the first framebuffer request. Only it
    # will read and write this shared connection after the handoff.
    sock.settimeout(None)
    app = subprocess.Popen([viewer], stdin=sock, start_new_session=True)
    # The VM can outlive its window. Reap the viewer when it closes.
    threading.Thread(target=app.wait, daemon=True).start()
    print("Opened Windows. Closing the window leaves the VM running. Reconnect with make view-windows.",
          flush=True)


def boot(vm, port, capture, viewer=None):
    start = time.monotonic()
    deadline = start + (180 if capture else 45)
    pressed = False
    with connect(vm, port, start + 30) as sock, sock.makefile("rb") as stream:
        while vm.poll() is None and time.monotonic() < deadline:
            pixels = frame(sock, stream)
            # The DVD prompt is a short line of white text at the top of
            # a black screen. Never send a key to the installer itself.
            white = b"\xff\xff\xff"
            if (not pressed and pixels[:800*24*4].count(white) > 250
                    and pixels[800*24*4:].count(0) > 800*576*3):
                for down in (1, 0):
                    sock.sendall(struct.pack(">BBxxI", 4, down, 32))
                    time.sleep(0.10)
                pressed = True
                print(f"\nSent Space at the Windows DVD prompt ({time.monotonic() - start:.1f}s).",
                      flush=True)
                if not capture:
                    if viewer:
                        display(sock, viewer)
                    return
            # Smoke check for the Windows 11 language picker on RAMFB.
            title = pixels[800*85*4:800*135*4]
            fields = pixels[800*150*4:800*230*4]
            if (pixels[0] > 50 and pixels[1] < 20 and pixels[2] < 50
                    and pixels.count(white) > 800*600 // 2
                    and sum(b > 190 and r < 120 for b, r in zip(title[::4], title[2::4])) > 300
                    and fields.count(b"\0\0\0") > 100):
                if capture:
                    save_png(capture, pixels)
                elif viewer:
                    display(sock, viewer)
                print(f"Setup screen at {time.monotonic() - start:.1f}s", flush=True)
                return
            time.sleep(0.5 if pressed else 0.20)
    raise RuntimeError("timed out waiting for Windows Setup")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", type=int, required=True)
    parser.add_argument("--machine", type=Path, help="Capybara disk containing windows.vm")
    parser.add_argument("--boot", choices=("auto", "dvd", "disk"), default="auto")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--test", type=Path, metavar="PNG")
    mode.add_argument("--viewer", type=Path, metavar="APP")
    parser.add_argument("command", nargs="*")
    args = parser.parse_args()
    if not 1 <= args.port <= 65535:
        parser.error("VNC port must be between 1 and 65535")
    if args.boot == "disk" and args.test:
        parser.error("test-windows needs a Setup DVD image")
    if not args.command:
        if not args.viewer:
            parser.error("provide a VM command or --viewer to attach")
        try:
            with connect(None, args.port, time.monotonic() + 8) as sock:
                display(sock, args.viewer)
        except (RuntimeError, ValueError, OSError) as error:
            sys.exit(f"Cannot open Windows on port {args.port}: {error}. Check make run-windows.")
        return
    if not args.machine:
        parser.error("starting a VM requires --machine")
    stdio = subprocess.PIPE if args.test else None
    # The child may fail to forward an occupied port after connect() has
    # already found another guest. Never send its console a boot key.
    try:
        with socket.socket() as probe:
            probe.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            probe.bind(("127.0.0.1", args.port))
    except OSError as error:
        sys.exit(f"Cannot bind Windows port {args.port}: {error}. "
                 "Use make view-windows or choose another WINDOWS_PORT.")
    try:
        from_disk = installed(args.machine, "dvd" if args.test else args.boot)
    except (ValueError, OSError, subprocess.CalledProcessError) as error:
        sys.exit(f"Cannot boot {args.machine}: {error}")
    print(f"Windows display  vnc://127.0.0.1:{args.port}", flush=True)
    if not args.test:
        print("This terminal controls Capybara. Use the separate display for Windows input.", flush=True)
    with subprocess.Popen(args.command, stdin=stdio, stdout=stdio) as vm:
        try:
            if from_disk:
                if args.viewer:
                    with connect(vm, args.port, time.monotonic() + 30) as sock:
                        display(sock, args.viewer)
            else:
                boot(vm, args.port, args.test, args.viewer)
        except (RuntimeError, ValueError, OSError) as error:
            print(error, file=sys.stderr)
            if args.test:
                raise
            print("Check 'log windows' here or use 'make view-windows' in another Mac terminal.",
                  file=sys.stderr)
        finally:
            if args.test:
                try:
                    for line in (b"", b"log windows", b"kill windows", b"poweroff"):
                        if vm.poll() is not None:
                            break
                        vm.stdin.write(line + b"\r")
                        vm.stdin.flush()
                        time.sleep(0.25)
                    output, _ = vm.communicate(timeout=6)
                except subprocess.TimeoutExpired:
                    vm.kill()
                    output, _ = vm.communicate()
                print(output.decode(errors="replace"))
            elif vm.poll() is None:
                vm.wait()
        if vm.returncode:
            raise SystemExit(vm.returncode)
        if args.test:
            for marker in (b"Capybara EL2", b"Capybara TPM 2.0 online", b"UEFI firmware"):
                if marker not in output:
                    raise RuntimeError(f"missing VM startup message {marker!r}")


if __name__ == "__main__":
    main()
