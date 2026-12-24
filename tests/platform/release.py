"""Check local archives or explicitly verify the latest published stable release."""
import hashlib
import json
import os
from pathlib import Path
import platform
import shutil
import struct
import subprocess
import sys
import tarfile
import tempfile

root = Path(__file__).resolve().parents[2]
native_os = platform.system().lower()
native_arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(
    platform.machine().lower(), platform.machine().lower())
native = f"{native_os}-{native_arch}"


def check_header(header, target):
    system, arch = target.split("-")
    if system == "linux":
        assert header[:6] == b"\x7fELF\x02\x01"
        machine = struct.unpack_from("<H", header, 18)[0]
        assert machine == {"amd64": 62, "arm64": 183}[arch]
    elif system == "darwin":
        assert header[:4] == bytes.fromhex("cffaedfe")
        machine = struct.unpack_from("<I", header, 4)[0]
        assert machine == {"amd64": 0x1000007, "arm64": 0x100000c}[arch]
    else:
        assert system == "windows" and header[:2] == b"MZ"
        offset = struct.unpack_from("<I", header, 60)[0]
        assert header[offset:offset + 4] == b"PE\0\0"
        machine = struct.unpack_from("<H", header, offset + 4)[0]
        assert machine == {"amd64": 0x8664, "arm64": 0xaa64}[arch]


def installer():
    return (["powershell.exe", "-NoProfile", "-NonInteractive", "-File",
                str(root / "scripts/install.ps1")] if native_os == "windows" else
               ["bash", str(root / "scripts/install.sh")])


def published():
    # Keep the developer's installation, profile and channel preference untouched.
    with tempfile.TemporaryDirectory() as temp:
        dest = Path(temp) / "test gx"
        env = dict(os.environ, GX_INSTALL_DIR=str(dest), GX_HOME=str(Path(temp) / "state"),
                   GX_AUTO_UPGRADE="0")
        env.pop("GX_RELEASE_DIR", None)
        subprocess.run(installer(), env=env, check=True, timeout=420)
        exe = "gx.exe" if native_os == "windows" else "gx"
        installed = dest / exe
        check_header(installed.read_bytes(), native)
        probe = Path(temp) / exe
        subprocess.run(["go", "build", "-ldflags", "-X main.releaseVersion=0.0.0 -X main.buildChannel=stable",
                        "-o", str(probe), "./cmd/gx"], cwd=root, check=True)
        for status in ("upgraded", "up_to_date"):
            result = json.loads(subprocess.check_output(
                [str(probe), "upgrade", "--channel", "stable", "--json"], cwd=temp,
                env=env, timeout=420))
            assert result["status"] == status, result
            assert probe.read_bytes() == installed.read_bytes(), "installer and updater disagree"
            version = subprocess.check_output([str(probe), "--version"], cwd=temp, env=env,
                                              timeout=15, text=True).strip()
            assert version == result["latest"], result
        print(f"{native} published install and upgrade passed for {version}")


def install(archive, checksum, exe, binary):
    command = installer()
    with tempfile.TemporaryDirectory() as temp:
        dest = Path(temp) / "test gx"
        env = dict(os.environ, GX_RELEASE_DIR=temp, GX_INSTALL_DIR=str(dest),
                   GX_HOME=str(Path(temp) / "state"), GX_AUTO_UPGRADE="0")
        shutil.copy2(archive, temp)
        shutil.copy2(checksum, temp)
        installed = dest / exe
        for _ in range(2):
            subprocess.run(command, env=env, check=True, timeout=60)
            assert installed.read_bytes() == binary
            version = subprocess.check_output([str(installed), "--version"], env=env,
                                              text=True, timeout=15).strip()
            if env.get("GX_RELEASE_VERSION"):
                assert version == env["GX_RELEASE_VERSION"].removeprefix("v"), version
        with (Path(temp) / archive.name).open("ab") as stream:
            stream.write(b"corrupt")
        result = subprocess.run(command, env=env, capture_output=True, timeout=60)
        assert result.returncode and b"Checksum mismatch" in result.stderr, result
        assert installed.read_bytes() == binary and list(dest.iterdir()) == [installed]


def check(directory, target):
    archive = directory / f"gx-{target}.tar.gz"
    checksum = directory / (archive.name + ".sha256")
    digest = hashlib.sha256(archive.read_bytes()).hexdigest()
    assert checksum.read_text().strip() == f"{digest}  {archive.name}"
    exe = "gx.exe" if target.startswith("windows-") else "gx"
    with tarfile.open(archive, "r:gz") as package:
        names = package.getnames()
        assert names.count(exe) == 1 and package.getmember(exe).isfile()
        assert {"README.md", "notices", "docs/permissions.md", "docs/verification.md"} <= set(names)
        binary = package.extractfile(exe).read()
        check_header(binary, target)
    if target == native:
        install(archive, checksum, exe, binary)
    print(f"{target} passed")


def check_bundle(directory):
    targets = [f"{system}-{arch}" for system in ("linux", "darwin", "windows")
               for arch in ("amd64", "arm64")]
    expected = {f"gx-{target}.tar.gz{suffix}" for target in targets for suffix in ("", ".sha256")}
    actual = {path.name for path in directory.iterdir()}
    if actual != expected:
        raise ValueError(f"Missing assets {sorted(expected - actual)}, unexpected assets {sorted(actual - expected)}")
    for name in expected:
        path = directory / name
        if path.is_symlink() or not path.is_file():
            raise ValueError(f"Expected regular release file {name}")
    # Validate every other archive before running the host executable.
    for target in sorted(targets, key=lambda name: name == native):
        check(directory, target)


if __name__ == "__main__":
    if sys.argv[1:2] == ["--bundle"]:
        if len(sys.argv) != 3 or not __debug__:
            sys.exit("Run python3 tests/platform/release.py --bundle DIRECTORY with assertions enabled")
        check_bundle(Path(sys.argv[2]))
        sys.exit(0)
    if sys.argv[1:] == ["--published"]:
        published()
        sys.exit(0)
    for target in sys.argv[2:] or [native]:
        check(Path(sys.argv[1]), target)
