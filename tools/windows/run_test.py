"""Launcher tests use no guest, credentials or installation media."""

import shutil
import socket
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import run


class LauncherTests(unittest.TestCase):
    vm = "guest=native image=qemu arg=-accel arg=kvm disk=windows"
    dvd = vm + " disk=setup"
    blank = "disk   windows  68719476736 bytes, 0 used"
    written = "disk   windows  68719476736 bytes, 14229176320 used"

    def test_auto(self):
        self.assertFalse(run.boot_from_disk(self.dvd, self.blank, "auto"))
        self.assertTrue(run.boot_from_disk(self.dvd, self.written, "auto"))
        self.assertTrue(run.boot_from_disk(self.vm, self.written, "auto"))

    def test_manual(self):
        self.assertFalse(run.boot_from_disk(self.dvd, self.written, "dvd"))
        self.assertTrue(run.boot_from_disk(self.dvd, self.blank, "disk"))
        with self.assertRaisesRegex(ValueError, "no Setup DVD"):
            run.boot_from_disk(self.vm, self.written, "dvd")

    def test_unknown_machine(self):
        with self.assertRaisesRegex(ValueError, "Old VMM"):
            run.boot_from_disk(self.vm.replace("arg=kvm", "arg=capybara"), self.written, "auto")
        with self.assertRaisesRegex(ValueError, "Missing"):
            run.boot_from_disk(self.dvd, "", "auto")

    def test_busy_port_never_connects_or_boots(self):
        with socket.socket() as other:
            other.bind(("127.0.0.1", 0))
            other.listen()
            argv = ["run.py", "--port", str(other.getsockname()[1]), "--machine", "vm.img",
                    "--", "qemu"]
            with patch("sys.argv", argv), patch("run.connect") as connect, \
                    patch("subprocess.Popen") as launch, self.assertRaisesRegex(SystemExit, "bind"):
                run.main()
            connect.assert_not_called()
            launch.assert_not_called()


class UpgradeTests(unittest.TestCase):
    def refuse(self, source, destination, reason):
        script = Path(__file__).resolve().with_name("image.sh")
        result = subprocess.run(["sh", script, destination, "", "", "", source],
                                cwd=source.parent, capture_output=True, text=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(reason, result.stderr)

    def test_keep_existing_destination(self):
        with tempfile.TemporaryDirectory() as directory:
            source = Path(directory) / "source.img"
            destination = Path(directory) / "my machine.img"
            destination.write_bytes(b"existing disk")
            self.refuse(source, destination, "Refusing to replace")
            self.assertEqual(destination.read_bytes(), b"existing disk")

    @unittest.skipUnless(shutil.which("lsof"), "requires lsof")
    def test_keep_active_disk(self):
        with tempfile.TemporaryDirectory() as directory:
            source = Path(directory) / "running machine.img"
            destination = Path(directory) / "new.img"
            source.write_bytes(b"live disk")
            with source.open("rb") as active:
                self.refuse(source, destination, "Shut Windows and Capybara down")
                self.assertEqual(active.read(), b"live disk")
            self.assertFalse(destination.exists())


if __name__ == "__main__":
    unittest.main()
