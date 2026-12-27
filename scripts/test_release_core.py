import io
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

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
        platforms = {
            "android": ["arm64"],
            "darwin": ["amd64", "arm64"],
            "freebsd": ["amd64", "arm64"],
            "linux": ["386", "amd64", "armv5", "armv6", "armv7", "arm64",
                      "loong64", "ppc64le", "riscv64", "s390x"],
            "openbsd": ["amd64", "arm64"],
            "windows": ["386", "amd64", "arm64"],
        }
        expected = []
        for system, arches in platforms.items():
            ext = "zip" if system == "windows" else "tar.gz"
            expected.extend(f"verge-tapd-0.1.1-rc.1-{system}-{arch}.{ext}" for arch in arches)
        self.assertCountEqual(names, expected)
        (self.directory / "verge-tapd-0.1.0-linux-amd64.tar.gz").touch()
        with patch.object(release, "smoke") as smoke, patch("platform.system", return_value="Linux"), \
                patch("platform.machine", return_value="x86_64"):
            release.verify(self.directory, self.version)
            smoke.assert_called_once()

    def test_target_selection(self):
        for system, machine, target in [
            ("Windows", "ARM64", "windows-arm64"),
            ("Windows", "AMD64", "windows-amd64"),
            ("Windows", "x86", "windows-386"),
            ("Darwin", "x86_64", "darwin-amd64"),
            ("Linux", "i686", "linux-386"),
            ("Linux", "armv5tel", "linux-armv5"),
            ("Linux", "armv6l", "linux-armv6"),
            ("Linux", "armv7l", "linux-armv7"),
            ("Linux", "loongarch64", "linux-loong64"),
            ("FreeBSD", "amd64", "freebsd-amd64"),
            ("OpenBSD", "aarch64", "openbsd-arm64"),
            ("Android", "arm64-v8a", "android-arm64"),
        ]:
            with self.subTest(target=target), patch("platform.system", return_value=system), \
                    patch("platform.machine", return_value=machine):
                self.assertEqual(release.host_target(), target)

    def test_arm_build_settings(self):
        for level in "567":
            self.assertEqual(release.build_settings(f"linux-armv{level}"), {
                "GOOS": "linux", "GOARCH": "arm", "GOARM": level, "CGO_ENABLED": "0",
            })
        self.assertEqual(release.build_settings("linux-arm64")["GOARCH"], "arm64")

    def test_extra_smoke(self):
        seen = []
        with patch.object(release, "host_target", return_value="windows-amd64"), \
                patch.object(release, "smoke", side_effect=lambda exe, _: seen.append(exe.read_bytes())):
            release.verify(self.directory, self.version, require_native=True,
                           also_smoke=["windows-386", "windows-amd64"])
        self.assertCountEqual(seen, [b"windows-amd64", b"windows-386"])

    @patch("release_core.time.sleep")
    def test_windows_cleanup(self, sleep):
        locked = PermissionError()
        locked.winerror = 5
        exe = Mock()
        exe.unlink.side_effect = [locked, None]
        release.remove_windows_exe(exe)
        sleep.assert_called_once()
        self.assertEqual(exe.unlink.call_count, 2)
        exe.unlink.side_effect = locked
        with self.assertRaises(PermissionError):
            release.remove_windows_exe(exe)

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
