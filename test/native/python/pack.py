"""Prepare an unmodified Astral static CPython and its Linux standard library."""

import hashlib
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
from zipfile import ZIP_DEFLATED, ZipFile

# The regular musl archives need a loader. Only use the +static variant.
RELEASE = "20261215"
VERSION = "3.15.3"
TARGETS = {
    "arm64": ("aarch64", "9fe4d42eec0584efe9910cd1a89265b6f99b0351c122e3c919a4a75589ea6493"),
    "amd64": ("x86_64", "22861b25a63c1cbab7be8f2ccb92a789783732ee806697cecfcbb0f14e9d3f83"),
}


def verify(path, checksum):
    sha = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1024 * 1024), b""):
            sha.update(chunk)
    if sha.hexdigest() != checksum:
        raise SystemExit(f"Checksum mismatch for {path}")


def fetch(arch, out):
    cpu, checksum = TARGETS[arch]
    name = f"cpython-{VERSION}+{RELEASE}-{cpu}-unknown-linux-musl-lto+static-full.tar.zst"
    path = out / name
    if path.exists():
        verify(path, checksum)
        return path
    url = f"https://github.com/astral-sh/python-build-standalone/releases/download/{RELEASE}/{name}"
    with tempfile.TemporaryDirectory(dir=out) as tmp:
        download = Path(tmp) / name
        subprocess.run(["curl", "-fsSL", "--retry", "3", "-o", download, url], check=True)
        verify(download, checksum)
        download.replace(path)
    return path


def prepare(arch, out):
    out.mkdir(parents=True, exist_ok=True)
    archive = fetch(arch, out)
    with tempfile.TemporaryDirectory(dir=out) as tmp:
        root = Path(tmp) / "python"
        lib = root / "install/lib/python3.15"
        # libedit can use a small terminfo entry for our serial console.
        # tic uses hex directory names on some hosts, initials on others.
        term = out / "dumb"
        if term.exists():
            term.unlink()
        if shutil.which("tic"):
            source = Path(tmp) / "console.ti"
            source.write_text(
                "dumb|Capybara serial console,\n"
                "    am, cols#80, lines#24, bel=^G, cr=^M, cud1=^J, ind=^J,\n",
                encoding="ascii",
            )
            database = Path(tmp) / "terminfo"
            subprocess.run(["tic", "-o", database, source], check=True)
            shutil.copyfile(next(database.glob("*/dumb")), term)
        subprocess.run(
            ["tar", "-xf", archive, "-C", tmp, "python/install/bin/python3.15",
             "python/install/lib/python3.15", "python/licenses"],
            check=True,
        )
        shutil.copyfile(root / "install/bin/python3.15", out / "python.elf")
        shutil.copyfile(lib / "os.py", out / "os.py")
        # zipimport keeps the source modules within the private disk's
        # directory-entry budget. The extensions are built into the ELF.
        with ZipFile(out / "python315.zip", "w", ZIP_DEFLATED) as z:
            for src in sorted(lib.rglob("*")):
                name = src.relative_to(lib)
                if name.parts[0] in ("site-packages", "ensurepip"):
                    continue
                if src.is_file() and src.suffix in (".py", ".json", ".txt", ".pem", ".crt"):
                    z.write(src, name)
            for src in sorted((root / "licenses").glob("*")):
                if src.is_file():
                    z.write(src, src.relative_to(root))
        # These tests open their own source or spawn a sibling script.
        tests = out / "test"
        tests.mkdir(exist_ok=True)
        for name in ("test_epoll", "test_select", "test_poll", "test_signal",
                     "signalinterproctester", "test_tempfile", "tf_inherit_check"):
            shutil.copyfile(lib / "test" / (name + ".py"), tests / (name + ".py"))
        (tests / "test_os").mkdir(exist_ok=True)
        for name in ("__init__.py", "test_os.py", "utils.py"):
            shutil.copyfile(lib / "test/test_os" / name, tests / "test_os" / name)


if __name__ == "__main__":
    prepare(sys.argv[1], Path(sys.argv[2]))
