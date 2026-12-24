"""Exercise the static interpreter, its bundled modules and the private disk."""

import asyncio
import fcntl
import json
import os
from pathlib import Path
import signal
import sqlite3
import ssl
import subprocess
import sys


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
