"""Verify zero-config project setup using a controlling terminal and fake Agents."""

import json
import os
from pathlib import Path
import runpy
import shlex
import shutil
import subprocess
import sys
import tempfile


terminal = runpy.run_path(str(Path(__file__).with_name("test-discussion-composer.py")))["terminal"]
PROMPT = "Initialize this project? [y/N]"


class Project:
    def __init__(self, binary, root, agents, files, *, commit=True):
        self.binary = binary
        self.root = root
        self.repo = root / "repo"
        self.home = root / "home"
        self.bin = root / "bin"
        self.calls = root / "agent-calls"
        root.mkdir()
        for directory in (self.repo, self.home, self.bin):
            directory.mkdir()
        self.env = {"HOME": str(self.home), "PATH": str(self.bin), "TERM": "xterm"}
        (self.bin / "git").symlink_to(shutil.which("git"))
        for kind in agents:
            self.fake_agent(self.bin / kind)
        self.git("init", "--template=", "-q")
        for name, text in files.items():
            (self.repo / name).write_text(text)
        if commit:
            self.git("add", ".")
            self.commit()

    def fake_agent(self, path):
        path.write_text(f"#!/bin/sh\nprintf 'called' >> {shlex.quote(str(self.calls))}\nexit 77\n")
        path.chmod(0o700)

    def git(self, *args):
        # Keep fixture commands synchronous and independent of host Git settings.
        env = {**self.env, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull,
               "GIT_NO_REPLACE_OBJECTS": "1", "GIT_OPTIONAL_LOCKS": "0",
               "GIT_NO_LAZY_FETCH": "1", "GIT_TERMINAL_PROMPT": "0"}
        return subprocess.check_output(
            ["git", "-c", "core.hooksPath=" + os.devnull, "-c", "core.fsmonitor=false",
             "-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "submodule.recurse=false",
             "-c", "core.quotePath=true", *args], cwd=self.repo, env=env, timeout=5)

    def commit(self):
        self.git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test",
                 "commit", "--allow-empty", "-qm", "fixture")

    def bean(self, *args, cwd=None):
        return subprocess.run([self.binary, *args], cwd=cwd or self.repo, env=self.env,
                              input=b"y\n", capture_output=True, timeout=5)

    def interactive(self, *args, cwd=None, controlling=None):
        # Darwin closes a controlling PTY when its session leader exits.
        if controlling is None:
            controlling = sys.platform == "linux"
        return terminal([self.binary, *args], self.env, 80, cwd or self.repo,
                        controlling=controlling, ready=None)

    def git_metadata(self):
        return {path.relative_to(self.repo): path.read_bytes()
                for path in (self.repo / ".git").rglob("*") if path.is_file()}

    def assert_uninitialized(self, metadata):
        current = self.git_metadata()
        assert current == metadata, (
            f"Git metadata changed (added={sorted(str(path) for path in current.keys() - metadata.keys())}, "
            f"removed={sorted(str(path) for path in metadata.keys() - current.keys())}, "
            f"changed={sorted(str(path) for path in current.keys() & metadata.keys() if current[path] != metadata[path])})"
        )
        assert not list(self.home.iterdir()) and not self.calls.exists()

    def verify_config(self, lead, reviewer, context, checks):
        state_file, = self.home.glob(".bean-projects/*/workspace.json")
        cfg = json.loads(state_file.read_text())["config"]
        assert cfg["main"] == "lead" and cfg["reviewer"] == "reviewer", cfg
        assert cfg["agents"] == {
            "lead": {"kind": lead, "command": str(self.bin / lead)},
            "reviewer": {"kind": reviewer, "command": str(self.bin / reviewer)},
        }, cfg
        assert cfg.get("context", []) == context and cfg["checks"] == checks, cfg
        assert not self.calls.exists()
        return state_file


def run(binary, root):
    go = Project(binary, root / "go", ("codex", "claude"), {
        "README.md": "committed description\n", "go.mod": "module example.test/fixture\n",
        "package.json": '{"scripts":{"lint":"ignore"}}',
    })
    (go.repo / "README.md").write_text("changed uncommitted description\n")
    (go.repo / "package.json").write_text('{"scripts":{"test":"uncommitted command"}}')
    go.fake_agent(go.repo / "codex")
    shadow = go.root / "shadow"
    shadow.mkdir()
    (shadow / "codex").symlink_to(go.repo / "codex")
    go.env["PATH"] = os.pathsep.join(map(str, (".", go.repo, shadow, go.bin)))
    before = go.git("status", "--porcelain=v1")
    original_git = go.git_metadata()
    for args in ((), ("workspace", "init", ".")):
        result = go.bean(*args)
        assert result.returncode == 1 and b"requires an interactive terminal" in result.stderr, result
        go.assert_uninitialized(original_git)

    for key in ("n\r", b"\x03"):
        with go.interactive(controlling=True if key == b"\x03" else None) as (proc, expect, send, _):
            expect(PROMPT)
            go.assert_uninitialized(original_git)
            send(key)
            expect("Initialization canceled.")
            assert proc.wait(timeout=5) == 0
        go.assert_uninitialized(original_git)

    with go.interactive() as (proc, expect, send, _):
        expect(PROMPT)
        go.commit()
        changed_git = go.git_metadata()
        send("y\r")
        expect("Git HEAD changed during setup")
        assert proc.wait(timeout=5) == 1
    go.assert_uninitialized(changed_git)

    nested = go.repo / "nested"
    nested.mkdir()
    with go.interactive(cwd=nested) as (_, expect, send, leave):
        summary = expect(PROMPT)
        for label in (b"lead: codex", b"reviewer: claude", b"Context: README.md", b"go test ./..."):
            assert label in summary, summary
        assert b"npm test" not in summary, summary
        go.assert_uninitialized(changed_git)
        send("y\r")
        expect("Talk to lead")
        leave()
    state_file = go.verify_config("codex", "claude", ["README.md"], {"go-test": {"argv": ["go", "test", "./..."]}})
    assert go.git("status", "--porcelain=v1") == before
    stored = state_file.read_bytes()
    with go.interactive() as (_, expect, _, leave):
        expect("Talk to lead", absent=(PROMPT,))
        leave()
    assert state_file.read_bytes() == stored

    npm = Project(binary, root / "npm", ("claude",), {"package.json": '{"scripts":{"test":"fixture"}}'})
    (npm.repo / "package.json").unlink()
    with npm.interactive("workspace", "init", ".") as (_, expect, send, leave):
        summary = expect(PROMPT)
        assert b"lead: claude" in summary and b"reviewer: claude" in summary and b"npm test" in summary, summary
        send("y\r")
        expect("Talk to lead")
        leave()
    npm.verify_config("claude", "claude", [], {"npm-test": {"argv": ["npm", "test"]}})

    unknown = Project(binary, root / "unknown", ("codex",), {})
    (unknown.repo / "go.mod").write_text("untracked marker\n")
    with unknown.interactive() as (_, expect, send, leave):
        expect(PROMPT, absent=("go test",))
        send("y\r")
        expect("Talk to lead")
        leave()
    unknown.verify_config("codex", "codex", [], {})

    missing = Project(binary, root / "missing", (), {})
    missing.fake_agent(missing.repo / "codex")
    (missing.bin / "codex").symlink_to(missing.repo / "codex")
    missing_git = missing.git_metadata()
    with missing.interactive() as (proc, expect, _, _):
        expect("no supported Agent CLI found in PATH", absent=(PROMPT,))
        expect("bean workspace init . /path/to/config.json")
        assert proc.wait(timeout=5) == 1
    missing.assert_uninitialized(missing_git)

    invalid = Project(binary, root / "empty", ("codex",), {}, commit=False)
    for cwd, message in ((invalid.repo, b"existing Git commit"), (invalid.root, b"in a Git working tree")):
        result = invalid.bean(cwd=cwd)
        assert result.returncode == 1 and message in result.stderr and not result.stdout, result
    assert not list(invalid.home.iterdir())
    assert not (invalid.repo / ".git" / "bean-project-id").exists()

    explicit = Project(binary, root / "explicit", (), {})
    cfg = explicit.root / "config.json"
    config = {"main": "fixture", "reviewer": "fixture",
              "agents": {"fixture": {"kind": "command", "command": "/bin/false"}}, "checks": {}}
    cfg.write_text(json.dumps(config))
    result = explicit.bean("workspace", "init", ".", cfg)
    assert result.returncode == 1 and b"configure at least one project check" in result.stderr
    config["checks"]["fixture"] = {"argv": ["/bin/true"]}
    cfg.write_text(json.dumps(config))
    result = explicit.bean("workspace", "init", ".", cfg)
    assert result.returncode == 0 and not result.stderr, result
    stored = json.loads((Path(json.loads(result.stdout)["workspace"]) / "workspace.json").read_text())["config"]
    assert stored == {**config, "parallelism": 2, "revisions": 2}, stored
    print(json.dumps({"confirmed_go_and_npm": True, "unknown_checks_empty": True, "rejected_noninteractive": True,
                      "rejected_non_git_and_unborn_head": True, "cancelled_without_writes": ["n", "Ctrl+C"],
                      "rejected_changed_head": True, "rejected_project_cli": True,
                      "safe_path_fallback": True,
                      "explicit_init_preserved": True, "actual_agent_launches": 0}))


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="bean-init-pty-") as tmp:
        run(Path(sys.argv[1]).resolve(), Path(tmp).resolve())
