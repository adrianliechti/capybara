"""Exercise the static interpreter, its bundled modules and the private disk."""

import asyncio
import errno
import fcntl
import json
import mmap
import os
from pathlib import Path
import signal
import socket
import sqlite3
import ssl
import subprocess
import sys
import threading


def contend():
    with open("/lock", "r+b") as f:
        for lock in (fcntl.lockf, fcntl.flock):
            try:
                lock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                continue
            raise AssertionError("acquired a conflicting lock")
        print("waiting", flush=True)
        fcntl.lockf(f, fcntl.LOCK_EX)
        print("range", flush=True)
        fcntl.flock(f, fcntl.LOCK_EX)


def locks():
    with open("/lock", "w+b") as f:
        fcntl.lockf(f, fcntl.LOCK_EX, 16, 32)
        fcntl.flock(f, fcntl.LOCK_EX)
        duplicate = os.dup(f.fileno())
        child = subprocess.Popen(
            [sys.executable, "-I", __file__, "child"], stdout=subprocess.PIPE
        )
        assert child.stdout.readline() == b"waiting\n"
        os.close(duplicate)  # Releases the process lock, keeps the flock.
        assert child.stdout.readline() == b"range\n"
        assert child.poll() is None
    assert child.wait(timeout=10) == 0
    child.stdout.close()


def shared_memory():
    with mmap.mmap(-1, 2 * mmap.PAGESIZE) as shared:
        shared[0] = 21
        pid = os.fork()
        if pid == 0:
            shared[-1] = shared[0] * 2
            os._exit(0)
        assert os.waitpid(pid, 0) == (pid, 0)
        assert shared[-1] == 42


def transfers():
    with open("/ranges", "w+b", buffering=0) as f:
        f.write(b"abcdef")
        fd = f.fileno()
        try:
            os.copy_file_range(fd, fd, 3, 0, 1)
        except OSError as error:
            assert error.errno == errno.EINVAL
        else:
            raise AssertionError("copied overlapping ranges")
        assert os.copy_file_range(fd, fd, 3, 1, 6) == 3
        assert f.tell() == 6 and f.read() == b"bcd"

    source, writer = os.pipe()
    reader, dest = os.pipe()
    try:
        os.splice(source, dest, 1, flags=os.SPLICE_F_NONBLOCK)
    except BlockingIOError:
        pass
    else:
        raise AssertionError("empty, open pipe reported EOF")

    # Wait first for input and then for output space. Leave the pipe head
    # partway through the page so the next transfer crosses its end.
    producer = threading.Timer(0.03, os.write, args=(writer, b"x" * 3000))
    producer.start()
    assert os.splice(source, dest, 3000) == 3000
    producer.join()
    assert os.read(reader, 3000) == b"x" * 3000
    assert os.write(dest, b"y" * 4096) == 4096
    data = bytes(range(256)) * 8
    assert os.write(writer, data) == len(data)
    os.close(writer)
    received = []
    consumer = threading.Timer(0.03, lambda: received.append(os.read(reader, 4096)))
    consumer.start()
    moved = 0
    while n := os.splice(source, dest, 4096):
        moved += n
    consumer.join()
    os.close(dest)
    assert received == [b"y" * 4096]
    assert moved == len(data) and os.read(reader, 4096) == data
    os.close(source)
    os.close(reader)

    # A delayed splice into a regular file resumes in the scheduler and
    # can release the kernel lock while writing to the physical disk.
    source, writer = os.pipe()
    with open("/ranges", "w+b", buffering=0) as f:
        producer = threading.Timer(0.03, os.write, args=(writer, data))
        producer.start()
        assert os.splice(source, f.fileno(), len(data), offset_dst=3) == len(data)
        producer.join()
        assert f.tell() == 0 and f.read() == b"\0\0\0" + data
    os.close(writer)
    os.close(source)


def discard_rights():
    # A pipe lets us observe the exact lifetime of the queued descriptor.
    def queue(client):
        reader, writer = os.pipe2(os.O_NONBLOCK)
        assert socket.send_fds(client, [b"x"], [writer]) == 1
        os.close(writer)
        try:
            os.read(reader, 1)
        except BlockingIOError:
            return reader
        raise AssertionError("lost a descriptor in transit")

    with socket.socket(socket.AF_UNIX) as listener, socket.socket(socket.AF_UNIX) as client:
        listener.bind(b"\0pending")
        listener.listen()
        client.connect(b"\0pending")
        reader = queue(client)
        listener.close()  # Drop the connection before accept.
        assert os.read(reader, 1) == b""
        os.close(reader)
    left, right = socket.socketpair()
    with left, right:
        reader = queue(left)
        right.shutdown(socket.SHUT_RD)
        assert os.read(reader, 1) == b""
        os.close(reader)


async def network():
    async def echo(reader, writer):
        writer.write(await reader.readexactly(4))
        await writer.drain()
        writer.close()
        await writer.wait_closed()

    async with await asyncio.start_server(echo, "127.0.0.1", 0) as server:
        reader, writer = await asyncio.open_connection(*server.sockets[0].getsockname())
        writer.write(b"ping")
        assert await reader.read() == b"ping"
        writer.close()
        await writer.wait_closed()


if sys.argv[1:] == ["child"]:
    contend()
    sys.exit(0)

print(sys.version, ssl.OPENSSL_VERSION, sqlite3.sqlite_version)
received = []
signal.signal(signal.SIGUSR1, lambda sig, frame: received.append(sig))
os.kill(os.getpid(), signal.SIGUSR1)
assert received == [signal.SIGUSR1]
locks()
shared_memory()
transfers()
discard_rights()
asyncio.run(asyncio.wait_for(network(), 10))
db = sqlite3.connect("/python.db")
with db:
    db.execute("CREATE TABLE IF NOT EXISTS starts (pid INTEGER)")
    db.execute("INSERT INTO starts VALUES (?)", (os.getpid(),))
    count = db.execute("SELECT count(*) FROM starts").fetchone()[0]
db.close()
p = Path("/result.json")
p.write_text(json.dumps({"count": count}))
print("python ok", json.loads(p.read_text())["count"])
