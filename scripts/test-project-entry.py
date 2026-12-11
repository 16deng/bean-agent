"""Run the no-argument client in a real Linux/macOS PTY with private fixture projects."""

import fcntl
import json
import os
from pathlib import Path
import pty
import select
import struct
import subprocess
import sys
import tempfile
import termios
import time


def check_entry(binary, root):
    env = {**os.environ, "HOME": str(root)}
    env.pop("BEAN_WORKSPACE", None)

    def bean(cwd, *args, ok=True, **overrides):
        result = subprocess.run([binary, *args], cwd=cwd, env={**env, **overrides},
                                capture_output=True, text=True, timeout=15)
        assert (result.returncode == 0) == ok, (args, result.stdout, result.stderr)
        return result.stdout if ok else result.stderr

    def project(directory):
        directory.mkdir(parents=True)
        subprocess.run(["git", "init", "-q", directory], check=True, env=env)
        subprocess.run(["git", "-C", directory, "-c", "user.name=Fixture", "-c",
                        "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "Base"],
                       check=True, env=env)
        return directory

    main = project(root / "a" / "同名项目")
    other = project(root / "b" / "同名项目")
    sub = main / "sub"
    sub.mkdir()
    assert "Git working tree" in bean(root, ok=False)
    assert "workspace init" in bean(sub, ok=False)
    assert not (root / ".bean-projects").exists()

    profile = {"kind": "command", "command": sys.executable, "args": [
        "-c", 'import json,sys; json.load(sys.stdin); print(json.dumps({"session":"fixture","text":"fixture reply"}))']}
    cfg = root / "config.json"
    cfg.write_text(json.dumps({"agents": {"lead": profile}, "main": "lead", "reviewer": "lead",
                               "checks": {"unit": {"argv": ["true"]}}}))
    state = Path(json.loads(bean(sub, "workspace", "init", ".", cfg))["workspace"])
    other_state = Path(json.loads(bean(other, "workspace", "init", ".", cfg))["workspace"])
    assert state != other_state
    assert "different Git repository" in bean(other, ok=False, BEAN_WORKSPACE=str(state))
    legacy = root / "legacy-state"
    bean(root, "workspace", "--state", legacy, "init", main, cfg)
    assert "requires a terminal" in bean(sub, ok=False, BEAN_WORKSPACE=str(legacy))
    legacy_file = legacy / "workspace.json"
    old_record = json.loads(legacy_file.read_text())
    del old_record["project_id"]  # The original schema recorded the execution path only.
    legacy_file.write_text(json.dumps(old_record))
    assert "bind-project" in bean(sub, ok=False, BEAN_WORKSPACE=str(legacy))
    assert "original execution worktree" in bean(other, "workspace", "--state", legacy, "bind-project", ok=False)
    assert json.loads(legacy_file.read_text()) == old_record
    bean(sub, "workspace", "--state", legacy, "bind-project")
    assert "requires a terminal" in bean(sub, ok=False, BEAN_WORKSPACE=str(legacy))
    bean(sub, "workspace", "discuss", "hello")
    assert json.loads(bean(other, "workspace", "status")).get("discussion", []) == []

    linked = root / "feature"
    subprocess.run(["git", "-C", main, "worktree", "add", "-q", "-b", "feature", linked], check=True, env=env)
    (linked / "nested").mkdir()
    shared = json.loads(bean(linked, "workspace", "status"))
    assert shared["repository"] == str(main)
    assert shared["discussion"] == json.loads(bean(sub, "workspace", "status"))["discussion"]

    # Navigate from another worktree to the same live discussion using only bean.
    master, slave = pty.openpty()
    try:
        fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 80, 0, 0))
        with subprocess.Popen([binary], cwd=linked / "nested", env=env, stdin=slave, stdout=slave, stderr=slave) as proc:
            try:
                output = bytearray()
                deadline = time.monotonic() + 10
                while b"fixture reply" not in output:
                    remaining = deadline - time.monotonic()
                    assert remaining > 0 and select.select([master], [], [], remaining)[0], bytes(output)
                    output.extend(os.read(master, 8192))
                os.write(master, b"\x03")
                assert proc.wait(timeout=5) == 0
            finally:
                if proc.poll() is None:
                    proc.kill()
    finally:
        os.close(master)
        os.close(slave)
    discussion = json.loads(bean(sub, "workspace", "status"))["discussion"]
    messages = [(m["role"], m["text"]) for m in discussion if m["role"] in ("user", "main")]
    assert messages == [("user", "hello"), ("main", "fixture reply")], messages
    # Explicit state is still usable by scripts outside the repository.
    assert json.loads(bean(root, "workspace", "--state", state, "status"))["repository"] == str(main)
    bean(root, "workspace", "--state", state, "run")

    # A new repository at the same filesystem path must not start the old scheduler.
    saved = (state / "workspace.json").read_bytes()
    main.rename(root / "saved-checkout")
    project(main)
    assert "workspace init" in bean(main, ok=False)
    replacement = Path(json.loads(bean(main, "workspace", "init", ".", cfg))["workspace"])
    assert replacement != state
    assert "different Git repository" in bean(main, ok=False, BEAN_WORKSPACE=str(state))
    assert "different Git repository" in bean(main, ok=False, BEAN_WORKSPACE=str(legacy))
    assert "already belongs" in bean(main, "workspace", "--state", legacy, "bind-project", ok=False)
    for command in (("discuss", "isolated"), ("plan", "isolated"), ("run",)):
        error = bean(root, "workspace", "--state", state, *command, ok=False)
        assert "different Git repository" in error, error
    assert json.loads(bean(root, "workspace", "--state", state, "status"))["discussion"]
    assert not json.loads(bean(main, "workspace", "status")).get("discussion")
    assert (state / "workspace.json").read_bytes() == saved


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="bean-project-entry-") as tmp:
        check_entry(Path(sys.argv[1]).resolve(), Path(tmp).resolve())
    print("PASS: linked worktrees share the discussion and execution binding; independent and replacement repositories are isolated")
