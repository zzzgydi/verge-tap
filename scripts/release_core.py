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
import zipfile

from smoke_core import smoke

ROOT = Path(__file__).resolve().parents[1]
CORE = ROOT / "core"
GO = os.getenv("GO") or "go"
TARGETS = ("darwin-arm64", "linux-amd64", "linux-arm64", "windows-amd64", "windows-arm64")
DOCS = ("LICENSE", "docs/tapd-api.md", "docs/runtime.md", "docs/core.md", "docs/mcp-inspect.md")


def archive_name(version, target):
    ext = "zip" if target.startswith("windows-") else "tar.gz"
    return f"verge-tapd-{version}-{target}.{ext}"


def compile_core(target, version, binary, identity):
    system, arch = target.split("-")
    subprocess.run(
        [GO, "build", "-mod=readonly", "-trimpath", "-buildvcs=false",
         "-ldflags", f"-s -w -X main.version={version}", "-o", binary, "./cmd/verge-tapd"],
        cwd=CORE, check=True,
        env={**os.environ, "CGO_ENABLED": "0", "GOOS": system, "GOARCH": arch},
    )
    if system == "darwin" and identity:
        flags = [] if identity == "-" else ["--timestamp", "--options", "runtime"]
        subprocess.run(["codesign", "--force", "--sign", identity, *flags, binary], check=True)
    info = json.loads(subprocess.check_output([GO, "version", "-m", "-json", binary]))
    settings = {item["Key"]: item["Value"] for item in info["Settings"]}
    if (settings["GOOS"], settings["GOARCH"], settings["CGO_ENABLED"]) != (system, arch, "0"):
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


def verify(directory, version, *, require_native=False):
    if (directory / "SHA256SUMS.txt").read_bytes() != checksums(directory, version):
        raise ValueError("SHA256SUMS.txt does not match the expected archives")
    machine = platform.machine().lower()
    arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(machine, machine)
    host = f"{platform.system().lower()}-{arch}"
    for target in TARGETS:
        archive = directory / archive_name(version, target)
        data = unpack_binary(archive)
        if target == host:
            with tempfile.TemporaryDirectory() as tmp:
                exe = Path(tmp) / ("verge-tapd.exe" if os.name == "nt" else "verge-tapd")
                exe.write_bytes(data)
                exe.chmod(0o755)
                if target == "darwin-arm64":
                    subprocess.run(["codesign", "--verify", "--strict", exe], check=True)
                smoke(exe, version)
        print(f"OK {archive.name}" + (" (native smoke)" if target == host else ""))
    if host not in TARGETS:
        if require_native:
            raise ValueError(f"No native smoke target for {host}")
        print(f"No native smoke target for {host}", file=sys.stderr)


def build(directory, version, *, require_native=False):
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
            binary = stage / ("verge-tapd.exe" if target.startswith("windows") else "verge-tapd")
            compile_core(target, version, binary, identity)
            archive = stage / archive_name(version, target)
            pack(archive, binary)
            if unpack_binary(archive) != binary.read_bytes():
                raise ValueError(f"packaged executable differs: {archive}")
            binary.unlink()
        (stage / "SHA256SUMS.txt").write_bytes(checksums(stage, version))
        verify(stage, version, require_native=require_native)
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
    parser.add_argument("--version", default=os.getenv("VERSION") or (CORE / "VERSION").read_text().strip())
    args = parser.parse_args()
    if not re.fullmatch(r"(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}(?:-[0-9A-Za-z]+(?:[.-][0-9A-Za-z]+)*)?", args.version):
        parser.error("expected a version such as 0.1.0 or 0.1.0-rc.1")
    directory = ROOT / "dist" / "core" / args.version
    if args.action == "build":
        build(directory, args.version, require_native=args.require_native)
    else:
        verify(directory, args.version, require_native=args.require_native)


if __name__ == "__main__":
    main()
