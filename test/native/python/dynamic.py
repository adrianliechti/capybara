"""Stage GNU CPython and DuckDB's binary wheel beside the matching loader."""

from pathlib import Path
import shutil
import subprocess
import sys
from zipfile import ZipFile

from pack import BASE, RELEASE, VERSION, download

TARGETS = {
    "arm64": (
        "aarch64",
        "f3cc37a6c2bc9e6e7b1dbae6c4b831a9c40721e06030b8421d0dc1669057e46d",
        "https://files.pythonhosted.org/packages/2c/d2/65e72713f60b02d93798f012faedf364e9cbc5e6b7ef123392872f779dfe/"
        "duckdb-2.0.1-cp312-abi3-manylinux_2_26_aarch64.manylinux_2_28_aarch64.whl",
        "ba06918b64d4061bd9ed722dc10adf66f9a10f96426e2403db93a36f590ba3dc",
    ),
    "amd64": (
        "x86_64",
        "8b24d2ebd7326059c68fabc9101526523421fc54b3a56e89e77b113111677da5",
        "https://files.pythonhosted.org/packages/0d/3e/da0560077b09e964a42c9e4ec735610aaf24e8f010aa46d33c3ef62760e1/"
        "duckdb-2.0.1-cp312-abi3-manylinux_2_27_x86_64.manylinux_2_28_x86_64.whl",
        "39ffeb136abed770a496e5592a464f18a07b1543e7ddb1ff6453215e179f1647",
    ),
}


def prepare(arch, cache, stage):
    cpu, checksum, url, wheel_checksum = TARGETS[arch]
    name = f"cpython-{VERSION}+{RELEASE}-{cpu}-unknown-linux-gnu-install_only_stripped.tar.gz"
    archive = download(cache, f"{BASE}/{name}", checksum)
    wheel = download(cache, url, wheel_checksum)
    subprocess.run(["tar", "-xf", archive, "-C", stage], check=True)
    python = stage / "python"
    source = python / "lib/python3.15"
    root = stage / "root"
    lib = root / "install/lib"
    dest = lib / "python3.15"
    shutil.copy(python / "bin/python3.15", stage / "python.elf")
    shutil.copy(python / "lib/libncursesw.so.6", root / "lib")
    term = root / "install/terminfo/d"
    term.mkdir(parents=True)
    shutil.copy(python / "share/terminfo/d/dumb", term)
    # Python needs to be able to import modules before it has loaded zlib.
    # Keep native extensions on the filesystem where dlopen can find them.
    shutil.copytree(source / "lib-dynload", dest / "lib-dynload",
                    ignore=shutil.ignore_patterns("_tkinter*"))
    shutil.copy(source / "os.py", dest)
    with ZipFile(lib / "python315.zip", "w") as z:
        for src in sorted(source.rglob("*")):
            name = src.relative_to(source)
            if name.parts[0] in ("lib-dynload", "site-packages", "ensurepip"):
                continue
            if src.is_file():
                z.write(src, name)
    with ZipFile(wheel) as z:
        z.extractall(dest / "site-packages")


if __name__ == "__main__":
    prepare(sys.argv[1], Path(sys.argv[2]), Path(sys.argv[3]))
