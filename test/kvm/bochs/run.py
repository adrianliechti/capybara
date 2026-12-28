"""Run the AMD64 KVM test and Linux on Bochs' Intel VMX implementation."""

import os
from pathlib import Path
import re
import shutil
import socket
import struct
import subprocess
import sys
import tempfile
import time

BUILD = Path("build/amd64").resolve()
PROMPT = b"capybara:/> "
SHELL = b"linux # \x1b[6n"


def flat_kernel():
    """The Bochs RAM loader takes raw segments, unlike QEMU's ELF loader."""
    data = (BUILD / "bochs/kernel.elf").read_bytes()
    image = bytearray(0x280000)
    header = struct.unpack_from("<Q", data, 32)[0]
    size, count = struct.unpack_from("<HH", data, 54)
    for i in range(count):
        kind, _, start, _, addr, n, length, _ = struct.unpack_from(
            "<II6Q", data, header + i * size)
        if kind != 1:
            continue
        at = addr - 0x40000000
        if at < 0 or at + length > len(image) or n > length or start + n > len(data):
            raise ValueError("bad kernel segment")
        image[at:at+n] = data[start:start+n]
    return image


def prepare(work):
    def disk(*args):
        subprocess.run([BUILD / "disk", *args], cwd=work, check=True)

    disk("create", "disk.img", "64")
    for name, elf, args in (("tiny", "kvm.elf", "arg=on"), ("linux", "linux/linux.elf", "")):
        disk("import-image", "disk.img", name, BUILD / elf)
        config = f"image={name} guest=native memory=256 cpus=1 hypervisor=on {args}\n"
        (work / "config.vm").write_text(config)
        disk("put", "disk.img", "config.vm", name + ".vm")
    info = struct.pack("<7I", (work / "disk.img").stat().st_size, 0, 0, 0, 0, 1536, 1)
    (work / "info.bin").write_bytes(info)
    (work / "kernel.bin").write_bytes(flat_kernel())
    # Bochs requires a VGA ROM even in serial-only mode. It is never executed.
    (work / "vga.rom").write_bytes(bytes(32768))
    shutil.copyfile(BUILD / "bochs/boot.rom", work / "boot.rom")


def exercise(stream):
    def expect(marker, required=b""):
        deadline = time.monotonic() + 90
        buf = bytearray()
        while not buf.endswith(marker):
            stream.settimeout(max(0.01, deadline - time.monotonic()))
            try:
                chunk = stream.recv(1)
            except socket.timeout as err:
                raise RuntimeError(f"timeout waiting for {marker!r}, got {buf[-400:]!r}") from err
            if not chunk or len(buf) > 32768 or time.monotonic() > deadline:
                raise RuntimeError(f"missing {marker!r}, got {buf[-400:]!r}")
            if chunk != b"\r":
                buf += chunk
            if marker == SHELL and buf.endswith(PROMPT):
                raise RuntimeError(f"Linux exited prematurely: {buf[-400:]!r}")
        if marker == SHELL:
            # Answer BusyBox's cursor query at the end of the prompt.
            stream.sendall(b"\x1b[1;9R")
            del buf[-4:]
        print(buf.decode(errors="replace"), end="", flush=True)
        if required not in buf:
            raise RuntimeError(f"did not see {required!r}")
        return buf

    def send(line):
        stream.sendall(line.encode() + b"\r")

    def free():
        send("mem")
        match = re.search(rb"free (\d+) KiB", expect(PROMPT))
        if not match:
            raise RuntimeError("missing memory report")
        return int(match[1])

    expect(PROMPT, b"Capybara OS  /  amd64")
    before = free()
    send("start tiny")
    expect(PROMPT, b"Started process")
    status = expect(PROMPT)
    send("log tiny")
    expect(PROMPT, b"KVM ok")
    if b"tiny exited with status 0" not in status or free() != before:
        raise RuntimeError("tiny KVM guest did not exit cleanly")
    send("start linux")
    expect(PROMPT, b"Started process")
    send("attach linux")
    expect(SHELL, b"Linux guest ready: Linux")
    send("sleep 0.02 && uname -m")
    expect(SHELL, b"\nx86_64\n")
    send("/bench")
    expect(SHELL, b"checksum=c63dbc153c6b3181")
    send("cat /proc/interrupts")
    expect(SHELL, b"virtio0\n")
    send("exit")
    expect(PROMPT, b"linux exited with status 0")
    if free() != before:
        raise RuntimeError("Linux guest leaked memory")
    print("\nIntel VMX test passed")


def run(work, binary):
    prepare(work)
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        listener.listen(1)
        listener.settimeout(10)
        port = listener.getsockname()[1]
        (work / "bochsrc").write_text(f"""display_library: nogui
cpu: model=corei7_haswell_4770, count=1, ips=500000000, reset_on_triple_fault=0, ignore_bad_msrs=0
memory: guest=1536, host=512, block_size=128
clock: sync=none, time0=local
romimage: file=boot.rom
vgaromimage: file=vga.rom
optramimage1: file=kernel.bin, address=0x40000000
optramimage2: file=info.bin, address=0x41fff000
optramimage3: file=disk.img, address=0x42000000
com1: enabled=1, mode=socket-client, dev=127.0.0.1:{port}
log: bochs.log
panic: action=fatal
""")
        with subprocess.Popen([binary, "-q", "-f", "bochsrc"], cwd=work,
                              stdin=subprocess.DEVNULL) as machine:
            try:
                stream, _ = listener.accept()
                with stream:
                    exercise(stream)
            finally:
                machine.terminate()
                try:
                    machine.wait(timeout=2)
                except subprocess.TimeoutExpired:
                    machine.kill()


if __name__ == "__main__":
    path = shutil.which(sys.argv[1])
    if not path:
        sys.exit("Set BOCHS to a VMX-enabled Bochs executable. See docs/linux.md.")
    with tempfile.TemporaryDirectory(dir=BUILD / "bochs") as folder:
        try:
            run(Path(folder), os.path.abspath(path))
        except Exception:
            log = Path(folder) / "bochs.log"
            if log.exists():
                print(log.read_text(errors="replace")[-1600:], file=sys.stderr)
            raise
