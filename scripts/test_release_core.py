import io
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import release_core as release


class ReleaseTest(unittest.TestCase):
    version = "0.1.1-rc.1"

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.directory = Path(tmp.name)
        self.archives = []
        for target in release.TARGETS:
            binary = self.directory / ("verge-tapd.exe" if target.startswith("windows-") else "verge-tapd")
            binary.write_bytes(target.encode())
            archive = self.directory / release.archive_name(self.version, target)
            release.pack(archive, binary)
            self.assertEqual(release.unpack_binary(archive), binary.read_bytes())
            self.archives.append(archive)
            binary.unlink()
        self.sums = self.directory / "SHA256SUMS.txt"
        self.sums.write_bytes(release.checksums(self.directory, self.version))

    def test_verge_assets(self):
        names = [line.split()[1] for line in self.sums.read_text().splitlines()]
        self.assertEqual(names, [
            "verge-tapd-0.1.1-rc.1-darwin-arm64.tar.gz",
            "verge-tapd-0.1.1-rc.1-linux-amd64.tar.gz",
            "verge-tapd-0.1.1-rc.1-linux-arm64.tar.gz",
            "verge-tapd-0.1.1-rc.1-windows-amd64.zip",
            "verge-tapd-0.1.1-rc.1-windows-arm64.zip",
        ])
        (self.directory / "verge-tapd-0.1.0-linux-amd64.tar.gz").touch()
        with patch.object(release, "smoke") as smoke, patch("platform.system", return_value="Linux"), \
                patch("platform.machine", return_value="x86_64"):
            release.verify(self.directory, self.version)
            smoke.assert_called_once()

    def test_windows_native_archive_selection(self):
        for machine, target in [("ARM64", "windows-arm64"), ("AMD64", "windows-amd64")]:
            with self.subTest(machine=machine), patch("platform.system", return_value="Windows"), \
                    patch("platform.machine", return_value=machine), \
                    patch.object(release, "smoke", side_effect=lambda exe, _: self.assertEqual(
                        exe.read_bytes(), target.encode())) as smoke:
                release.verify(self.directory, self.version, require_native=True)
                smoke.assert_called_once()

    def test_require_native(self):
        with patch("platform.machine", return_value="unsupported"):
            with self.assertRaisesRegex(ValueError, "No native smoke target"):
                release.verify(self.directory, self.version, require_native=True)

    def test_missing_execute_permission(self):
        with tarfile.open(self.archives[0], "w:gz") as archive:
            for name in ["verge-tapd", *release.DOCS]:
                entry = tarfile.TarInfo(name)
                entry.mode = 0o644
                archive.addfile(entry)
        with self.assertRaisesRegex(ValueError, "execute permission"):
            release.unpack_binary(self.archives[0])

    def test_invalid_version(self):
        with patch("sys.argv", ["release_core.py", "build", "--version", "v0.1.0"]), \
                patch("sys.stderr", new_callable=io.StringIO):
            with self.assertRaises(SystemExit) as result:
                release.main()
            self.assertEqual(result.exception.code, 2)

    def test_bad_digest(self):
        self.archives[-1].write_bytes(b"changed")
        with self.assertRaisesRegex(ValueError, "SHA256SUMS"):
            release.verify(self.directory, self.version)

    def test_missing_file(self):
        self.archives[0].unlink()
        with self.assertRaises(FileNotFoundError):
            release.verify(self.directory, self.version)

    def test_incomplete_manifest(self):
        self.sums.write_bytes(b"")
        with self.assertRaisesRegex(ValueError, "SHA256SUMS"):
            release.verify(self.directory, self.version)
