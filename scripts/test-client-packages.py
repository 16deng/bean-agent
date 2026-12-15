"""Verify the four candidate archives, then install, upgrade, and roll back on this host."""

import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile


targets = {(system, arch) for system in ("linux", "darwin") for arch in ("amd64", "arm64")}
package_files = {"bean", "install.py", "INSTALL.md", "manifest.json"}


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def unpack(directory, work):
    lines = (directory / "SHA256SUMS").read_text(encoding="utf-8").splitlines()
    assert len(lines) == len(targets)
    result = {}
    for line in lines:
        checksum, name = line.split()
        assert sha(directory / Path(name).name) == checksum
        match = re.fullmatch(r"bean-agent-([0-9a-f]{40})-(linux|darwin)-(arm64|amd64)\.tar\.gz", name)
        assert match is not None, name
        commit, system, arch = match.groups()
        assert (system, arch) not in result
        root = work / name.removesuffix(".tar.gz")
        root.mkdir()
        with tarfile.open(directory / name) as archive:
            files = {}
            for member in archive.getmembers():
                if member.isdir():
                    assert member.name == root.name
                else:
                    parent, file = member.name.split("/")
                    assert parent == root.name and file in package_files
                    assert member.isfile() and file not in files
                    files[file] = archive.extractfile(member).read()
            assert files.keys() == package_files
            for file, body in files.items():
                (root / file).write_bytes(body)
        manifest = json.loads((root / "manifest.json").read_text(encoding="utf-8"))
        assert manifest == {"commit": commit, "os": system, "arch": arch,
                            "files": {file: sha(root / file) for file in package_files - {"manifest.json"}}}
        info = subprocess.check_output(["go", "version", "-m", root / "bean"], text=True)
        for field in (f"vcs.revision={commit}", "vcs.modified=false", f"GOOS={system}", f"GOARCH={arch}"):
            assert f"\tbuild\t{field}\n" in info, (field, info)
        result[(system, arch)] = (root, commit)
    assert result.keys() == targets and len({rev for _, rev in result.values()}) == 1
    return result


def install(package, prefix, error=None):
    result = subprocess.run([sys.executable, package / "install.py", "--prefix", prefix],
                            capture_output=True, text=True, timeout=20)
    if error is None:
        assert result.returncode == 0, result.stderr
        assert (prefix / "bin" / "bean").is_file()
    else:
        assert result.returncode != 0 and error in result.stderr, result.stderr


def verify_upgrade(previous, candidate, work):
    host = (platform.system().lower(), {"x86_64": "amd64", "aarch64": "arm64", "arm64": "arm64"}[platform.machine()])
    old, old_revision = previous[host]
    new, new_revision = candidate[host]
    assert old_revision != new_revision
    prefix = work / "local"
    binary = prefix / "bin" / "bean"
    install(old, prefix)
    first_binary = binary.resolve()

    def check_version(revision):
        actual = subprocess.check_output([binary, "version"], cwd=work, text=True)
        assert f"VCS revision: {revision}\n" in actual
        assert "VCS working tree: clean\n" in actual

    check_version(old_revision)
    repo, state = work / "project", work / "state"
    subprocess.run(["git", "init", "-q", repo], check=True)
    subprocess.run(["git", "-C", repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test",
                    "commit", "--allow-empty", "-qm", "Base"], check=True)
    adapter = {"kind": "command", "command": sys.executable, "args": ["-c",
        "import json,sys; json.load(sys.stdin); print(json.dumps(dict(session='fixture',text='package install reply')))"]}
    config = work / "config.json"
    config.write_text(json.dumps({"main": "lead", "reviewer": "lead", "agents": {"lead": adapter},
                                 "checks": {"project": {"argv": ["true"]}}}), encoding="utf-8")

    def workspace(*args):
        return json.loads(subprocess.check_output([binary, "workspace", "--state", state, *args], cwd=repo))

    workspace("init", ".", config)
    workspace("discuss", "hello from the older install")
    original = workspace("status")["discussion"]
    install(new, prefix)
    check_version(new_revision)
    second_binary = binary.resolve()
    assert second_binary != first_binary and first_binary.is_file()
    assert workspace("status")["discussion"] == original

    corrupted = work / "corrupted"
    shutil.copytree(old, corrupted)
    with (corrupted / "bean").open("ab") as file:
        file.write(b"damaged")
    install(corrupted, prefix, error="package digest mismatch")
    other = next(package for target, (package, _) in candidate.items() if target != host)
    install(other, prefix, error="host platform does not match")
    assert binary.resolve() == second_binary
    check_version(new_revision)

    unmanaged = work / "unmanaged"
    (unmanaged / "bin").mkdir(parents=True)
    existing = unmanaged / "bin" / "bean"
    existing.write_bytes(b"existing file")
    install(new, unmanaged, error="existing unmanaged executable")
    assert existing.read_bytes() == b"existing file"

    outside = work / "outside"
    outside.mkdir()
    foreign = outside / "bean"
    foreign.write_bytes(b"existing file")
    for index, relative in enumerate(("bin", "lib", "lib/bean-agent", "lib/bean-agent/versions")):
        linked_prefix = work / f"linked-prefix-{index}"
        directory = linked_prefix / relative
        directory.parent.mkdir(parents=True)
        directory.symlink_to(outside, target_is_directory=True)
        install(new, linked_prefix, error="existing unmanaged directory")
        assert directory.is_symlink() and list(outside.iterdir()) == [foreign]
        assert foreign.read_bytes() == b"existing file"
        assert not (linked_prefix / "lib/bean-agent/current").exists()

    linked_lock_prefix = work / "linked-lock-prefix"
    linked_lock = linked_lock_prefix / "lib/bean-agent/.install.lock"
    linked_lock.parent.mkdir(parents=True)
    lock_target = outside / "lock"
    linked_lock.symlink_to(lock_target)
    install(new, linked_lock_prefix, error="BeanAgent install:")
    assert not lock_target.exists() and not (linked_lock_prefix / "bin/bean").exists()

    install(old, prefix)
    assert binary.resolve() == first_binary and second_binary.is_file()
    check_version(old_revision)
    assert workspace("status")["discussion"] == original
    print(json.dumps({"platform": "/".join(host), "archives_checked": len(previous) + len(candidate),
                      "previous": old_revision, "candidate": new_revision, "upgrade": True, "rollback": True,
                      "history_retained": True, "corrupt_and_wrong_platform_refused": True,
                      "unmanaged_executable_preserved": True, "linked_paths_refused": True}))


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="bean-client-packages-") as temp:
        work = Path(temp)
        verify_upgrade(unpack(Path(sys.argv[1]), work), unpack(Path(sys.argv[2]), work), work)
