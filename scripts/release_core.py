"""Build and verify the standalone archives consumed by Verge."""

import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import subprocess
import sys
import tarfile
import tempfile
import time
import zipfile

from smoke_core import smoke

ROOT = Path(__file__).resolve().parents[1]
CORE = ROOT / "core"
GO = os.getenv("GO") or "go"
# Keep the release set explicit so a failed port cannot silently disappear.
TARGETS = (
    "android-arm64",
    "darwin-amd64", "darwin-arm64",
    "freebsd-amd64", "freebsd-arm64",
    "linux-386", "linux-amd64", "linux-armv5", "linux-armv6", "linux-armv7", "linux-arm64",
    "linux-loong64", "linux-ppc64le", "linux-riscv64", "linux-s390x",
    "openbsd-amd64", "openbsd-arm64",
    "windows-386", "windows-amd64", "windows-arm64",
)
DOCS = ("LICENSE", "docs/tapd-api.md", "docs/runtime.md", "docs/core.md", "docs/mcp-inspect.md")


def archive_name(version, target):
    ext = "zip" if target.startswith("windows-") else "tar.gz"
    return f"verge-tapd-{version}-{target}.{ext}"


def build_settings(target):
    system, arch = target.split("-")
    settings = {"CGO_ENABLED": "0", "GOOS": system, "GOARCH": arch}
    if arch.startswith("armv"):
        settings.update(GOARCH="arm", GOARM=arch[-1])
    elif arch == "amd64":
        settings["GOAMD64"] = "v1"
    elif arch == "386":
        settings["GO386"] = "sse2"
    return settings


def compile_core(target, version, binary, identity):
    expected = build_settings(target)
    subprocess.run(
        [GO, "build", "-mod=readonly", "-trimpath", "-buildvcs=false",
         "-ldflags", f"-s -w -X main.version={version}", "-o", binary, "./cmd/verge-tapd"],
        cwd=CORE, check=True,
        env={**os.environ, **expected},
    )
    if expected["GOOS"] == "darwin" and identity:
        flags = [] if identity == "-" else ["--timestamp", "--options", "runtime"]
        subprocess.run(["codesign", "--force", "--sign", identity, *flags, binary], check=True)
    info = json.loads(subprocess.check_output([GO, "version", "-m", "-json", binary]))
    settings = {item["Key"]: item["Value"] for item in info["Settings"]}
    if not expected.items() <= settings.items():
        raise ValueError(f"wrong build settings for {target}")


def pack(archive, binary):
    # Normalize timestamps and modes so repeated unsigned builds have stable digests.
    files = [(binary.name, binary, 0o755), *((name, ROOT / name, 0o644) for name in DOCS)]
    if archive.suffix == ".zip":
        with zipfile.ZipFile(archive, "w") as out:
            for name, path, mode in files:
                entry = zipfile.ZipInfo(name)
                entry.create_system = 3
                entry.external_attr = (0o100000 | mode) << 16
                out.writestr(entry, path.read_bytes(), compress_type=zipfile.ZIP_DEFLATED)
    else:
        with gzip.GzipFile(archive, "wb", mtime=0) as stream, tarfile.open(fileobj=stream, mode="w") as out:
            for name, path, mode in files:
                entry = tarfile.TarInfo(name)
                entry.mode, entry.size = mode, path.stat().st_size
                with path.open("rb") as source:
                    out.addfile(entry, source)


def unpack_binary(archive):
    if archive.suffix == ".zip":
        with zipfile.ZipFile(archive) as src:
            if src.namelist() != ["verge-tapd.exe", *DOCS] or src.testzip():
                raise ValueError(f"invalid ZIP contents: {archive}")
            return src.read("verge-tapd.exe")
    with tarfile.open(archive, "r:gz") as src:
        if src.getnames() != ["verge-tapd", *DOCS] or not all(m.isfile() for m in src):
            raise ValueError(f"invalid tar contents: {archive}")
        if not src.getmember("verge-tapd").mode & 0o111:
            raise ValueError(f"missing execute permission: {archive}")
        return src.extractfile("verge-tapd").read()


def checksums(directory, version):
    lines = []
    for target in TARGETS:
        name = archive_name(version, target)
        digest = hashlib.sha256((directory / name).read_bytes()).hexdigest()
        lines.append(f"{digest}  {name}\n")
    return "".join(lines).encode("ascii")


def host_target():
    system = "android" if hasattr(sys, "getandroidapilevel") else platform.system().lower()
    machine = platform.machine().lower()
    arch = {
        "x86_64": "amd64", "aarch64": "arm64", "arm64-v8a": "arm64",
        "i386": "386", "i486": "386", "i586": "386", "i686": "386", "x86": "386",
        "armv5tel": "armv5", "armv6l": "armv6", "armv7l": "armv7", "armv8l": "armv7",
        "loongarch64": "loong64", "powerpc64le": "ppc64le",
    }.get(machine, machine)
    return f"{system}-{arch}"


def remove_windows_exe(exe):
    # Windows on ARM can keep a translated x86 executable mapped briefly after exit.
    for _ in range(10):
        try:
            exe.unlink()
            return
        except PermissionError as err:
            if err.winerror not in (5, 32):
                raise
            time.sleep(0.05)
    exe.unlink()


def verify(directory, version, *, require_native=False, also_smoke=()):
    if (directory / "SHA256SUMS.txt").read_bytes() != checksums(directory, version):
        raise ValueError("SHA256SUMS.txt does not match the expected archives")
    host = host_target()
    for target in TARGETS:
        archive = directory / archive_name(version, target)
        data = unpack_binary(archive)
        result = "archive"
        if target == host or target in also_smoke:
            with tempfile.TemporaryDirectory() as tmp:
                exe = Path(tmp) / ("verge-tapd.exe" if target.startswith("windows-") else "verge-tapd")
                exe.write_bytes(data)
                exe.chmod(0o755)
                if target == "darwin-arm64":
                    subprocess.run(["codesign", "--verify", "--strict", exe], check=True)
                try:
                    smoke(exe, version)
                finally:
                    if os.name == "nt":
                        remove_windows_exe(exe)
            result = "native smoke" if target == host else "extra smoke"
        print(f"OK {archive.name} ({result})")
    if host not in TARGETS:
        if require_native:
            raise ValueError(f"No native smoke target for {host}")
        print(f"No native smoke target for {host}", file=sys.stderr)


def build(directory, version, *, require_native=False, also_smoke=()):
    identity = os.getenv("SIGN_IDENTITY")
    if identity and sys.platform != "darwin":
        raise ValueError("SIGN_IDENTITY requires macOS")
    subprocess.run([GO, "mod", "verify"], cwd=CORE, check=True)
    subprocess.run([GO, "vet", "./..."], cwd=CORE, check=True)
    subprocess.run([GO, "test", "-race", "-count=1", "./..."], cwd=CORE, check=True)
    directory.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=directory.parent) as tmp:
        stage = Path(tmp)
        for target in TARGETS:
            print(f"Building {target}", flush=True)
            binary = stage / ("verge-tapd.exe" if target.startswith("windows") else "verge-tapd")
            compile_core(target, version, binary, identity)
            archive = stage / archive_name(version, target)
            pack(archive, binary)
            if unpack_binary(archive) != binary.read_bytes():
                raise ValueError(f"packaged executable differs: {archive}")
            binary.unlink()
        (stage / "SHA256SUMS.txt").write_bytes(checksums(stage, version))
        verify(stage, version, require_native=require_native, also_smoke=also_smoke)
        directory.mkdir(exist_ok=True)
        for target in TARGETS:
            name = archive_name(version, target)
            (stage / name).replace(directory / name)
        (stage / "SHA256SUMS.txt").replace(directory / "SHA256SUMS.txt")
    print(f"Core release: {directory}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("build", "verify"))
    parser.add_argument("--require-native", action="store_true")
    parser.add_argument("--also-smoke", action="append", choices=TARGETS, default=[],
                        help="also run an archive via host compatibility support or emulation")
    parser.add_argument("--version", default=os.getenv("VERSION") or (CORE / "VERSION").read_text().strip())
    args = parser.parse_args()
    if not re.fullmatch(r"(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}(?:-[0-9A-Za-z]+(?:[.-][0-9A-Za-z]+)*)?", args.version):
        parser.error("expected a version such as 0.1.0 or 0.1.0-rc.1")
    directory = ROOT / "dist" / "core" / args.version
    action = build if args.action == "build" else verify
    action(directory, args.version, require_native=args.require_native, also_smoke=args.also_smoke)


if __name__ == "__main__":
    main()
