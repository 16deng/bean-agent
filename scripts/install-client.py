#!/usr/bin/env python3
"""Install a verified BeanAgent package into a user-owned prefix on Linux or macOS."""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import sys
import tempfile


FILES = {"bean", "install.py", "INSTALL.md"}


def sha(path):
    if path.is_symlink() or not path.is_file():
        raise ValueError(f"regular package file required: {path}")
    return hashlib.sha256(path.read_bytes()).hexdigest()


def verify(root, manifest):
    if set(manifest["files"]) != FILES:
        raise ValueError("unexpected package contents")
    for name, expected in manifest["files"].items():
        if sha(root / name) != expected:
            raise ValueError("package digest mismatch: " + name)


def read_manifest(path):
    if path.is_symlink() or not path.is_file():
        raise ValueError("regular package manifest required")
    return json.loads(path.read_text(encoding="utf-8"))


def install(prefix):
    source = Path(__file__).resolve().parent
    manifest = read_manifest(source / "manifest.json")
    rev = manifest["commit"]
    arch = {"aarch64":"arm64", "arm64":"arm64", "x86_64":"amd64"}.get(platform.machine())
    if not re.fullmatch("[0-9a-f]{40}", rev) or (manifest["os"], manifest["arch"]) != (platform.system().lower(), arch):
        raise ValueError("package commit or host platform does not match")
    verify(source, manifest)
    libdir = prefix / "lib"
    root = libdir / "bean-agent"
    versions = root / "versions"
    bindir = prefix / "bin"
    for directory in (bindir, libdir, root, versions):
        if directory.is_symlink():
            raise ValueError(f"existing unmanaged directory at {directory}")
    versions.mkdir(mode=0o700, parents=True, exist_ok=True)
    bindir.mkdir(parents=True, exist_ok=True)
    entry = bindir / "bean"
    target = "../lib/bean-agent/current/bean"
    name = f"{rev}-{manifest['os']}-{arch}"
    lock_fd = os.open(root / ".install.lock", os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    with os.fdopen(lock_fd, "r+") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if os.path.lexists(entry) and (not entry.is_symlink() or os.readlink(entry) != target):
            raise ValueError(f"existing unmanaged executable at {entry}")
        current = root / "current"
        if os.path.lexists(current) and (not current.is_symlink() or not re.fullmatch(r"versions/[0-9a-f]{40}-(linux|darwin)-(arm64|amd64)", os.readlink(current))):
            raise ValueError(f"existing unmanaged path at {current}")
        release = versions / name
        with tempfile.TemporaryDirectory(prefix=".install-", dir=root) as staging:
            stage = Path(staging)
            if os.path.lexists(release):
                if release.is_symlink() or not release.is_dir():
                    raise ValueError("installed release must be a directory")
                if read_manifest(release / "manifest.json") != manifest:
                    raise ValueError("installed manifest differs from the package")
                verify(release, manifest)
                if not os.access(release / "bean", os.X_OK):
                    raise ValueError(f"installed binary has no execute permission: {release / 'bean'}")
            else:
                files = stage / "files"
                files.mkdir()
                for file in FILES | {"manifest.json"}:
                    shutil.copyfile(source / file, files / file)
                    (files / file).chmod(0o755 if file == "bean" else 0o644)
                verify(files, manifest)
                files.rename(release)
            link = stage / "current"
            link.symlink_to("versions/" + name)
            os.replace(link, current)
            # Expose a new CLI only after the target release is usable.
            # An existing managed entry follows the single atomic switch above.
            if not os.path.lexists(entry):
                entry.symlink_to(target)
    print(f"Installed {rev} at {entry}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--prefix", type=Path, default=Path.home() / ".local")
    try:
        install(parser.parse_args().prefix.expanduser().resolve())
    except (OSError, ValueError, KeyError, TypeError) as error:
        sys.exit(f"BeanAgent install: {error}")
