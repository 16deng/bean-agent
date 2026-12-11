"""Run the existing workspace Agent fixture from a real terminal."""

import base64
import json
import os
from pathlib import Path
import runpy
import stat
import subprocess
import sys
import tempfile
import time


fixture = runpy.run_path(str(Path(__file__).with_name("test-discussion-composer.py")))
terminal, await_json = fixture["terminal"], fixture["await_json"]


def run(binary, agent, sandbox, root, columns, rows):
    env = {"PATH": os.environ["PATH"], "HOME": str(root / "home"), "TERM": "xterm",
           "LANG": "C.UTF-8", "BEAN_MVP_AGENT_FIXTURE": str(root)}
    Path(env["HOME"]).mkdir()
    repo = root / "repo"
    repo.mkdir()

    def git(*args, cwd=repo, data=None):
        return subprocess.check_output(["git", *args], cwd=cwd, env=env, input=data)

    git("init", "-q")
    original = {"alpha.txt": "alpha before\n", "beta.txt": "beta before\n", "old.txt": "deprecated\n",
                "legacy.sh": "#!/bin/sh\n# 保留原字节\nprintf 'ok\\n'",
                "README.md": "Official project description\n", "rules.md": "Alpha acceptance rules\n",
                "private.txt": "PRIVATE_FIXTURE_NEVER_SENT\n"}
    for path, body in original.items():
        (repo / path).write_text(body, encoding="utf-8")
    (repo / "legacy.sh").chmod(0o700)
    git("add", ".")
    git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Initial commit")
    (repo / "beta.txt").write_text("owner uncommitted edit\n")
    (repo / "legacy.sh").write_text("owner staged source edit\n")
    git("add", "--", "legacy.sh")
    (repo / "legacy.sh").write_text("owner unstaged source edit\n")
    source_status = git("status", "--porcelain=v1", "-z")
    source_index = git("ls-files", "--stage", "-z")
    source_files = {path: ((repo / path).read_bytes(), (repo / path).stat().st_mode) for path in original}

    config = root / "config.json"
    command = {"kind": "command", "command": str(agent), "args": ["-test.run=^TestWorkspaceAgentProcess$"]}
    config.write_text(json.dumps({
        "main": "main", "reviewer": "reviewer", "sandbox": str(sandbox), "parallelism": 2,
        "agents": {name: command for name in ("main", "reviewer", "dev-one", "dev-two")},
        "checks": {
            "alpha": {"argv": ["/bin/sh", "-c", "test \"$(cat alpha.txt)\" = 'alpha after' && test \"$(cat new.txt)\" = 'new artifact'"]},
            "beta": {"argv": ["/bin/sh", "-c", "test \"$(cat beta.txt)\" = 'beta after' && test ! -e old.txt && test ! -e legacy.sh && test \"$(scripts/maintain.sh)\" = 'ok'"]},
        },
        "context": ["README.md"], "knowledge": ["rules.md"],
    }))
    initialized = subprocess.check_output([binary, "workspace", "init", ".", config], cwd=repo, env=env)
    ledger = Path(json.loads(initialized)["workspace"]) / "workspace.json"

    def go_to(send, page):
        send(b"\x10" + b"\x1b[B" * page + b"\r")

    def confirm_version(expect, verb, digest, width, action="y Confirm  n Cancel"):
        width -= 1
        wrapped = "\n".join(digest[n:n + width] for n in range(0, len(digest), width))
        expect(action, visible=(verb, "\n" + wrapped + "\n"))

    controls = {}
    with terminal([binary], env, columns, repo, controls=controls) as (_, expect, send, leave):
        expect("Talk to main")
        if rows != 20:
            controls["resize"](columns, rows)
        expect(f"\x1b[{rows - 2};3H")
        send("PRIVATE_MAIN_ONLY: 请并行更新这两个模块，保留原工作区改动。\r")
        expect("I can work independently")
        send("/plan 请拟定并行方案，包含独立审查。\r")
        plan = await_json(ledger, lambda state: len(state.get("issues", [])) == 1)["issues"][0]
        assert plan["phase"] == "draft" and not plan["runs"]
        go_to(send, 1)
        expect("#1  draft")
        send(b"\r")
        expect("#1 Issue message")
        comment = "@dev-one Keep the output newline"
        send(comment + "\r")
        expect("Message saved to issue #1")
        go_to(send, 2)
        expect("Review plan  #1")
        send(b"\r")
        expect("Plan #1 awaiting approval")
        expect("a Approve")
        send("a")
        confirm_version(expect, "Approve plan #1?", plan["digest"], columns)
        resized = (80, 24) if columns == 40 else (40, 20)
        controls["resize"](*resized)
        confirm_version(expect, "Approve plan #1?", plan["digest"], resized[0], "a Review  n Cancel")
        controls["resize"](columns, rows)
        confirm_version(expect, "Approve plan #1?", plan["digest"], columns, "a Review  n Cancel")
        send("a")
        confirm_version(expect, "Approve plan #1?", plan["digest"], columns)
        approved_at = time.monotonic()
        send("y")
        expect("Approved plan #1")
        approved = json.loads(ledger.read_text())
        assert approved["issues"][0]["approved"]
        approval_count = len(approved["discussion_commands"])
        send("q")
        expect("Accept delivery  #1")
        delivery_ms = round(1000 * (time.monotonic() - approved_at), 1)

        delivered = ledger.read_bytes()
        issue = json.loads(delivered)["issues"][0]
        assert issue["phase"] == "awaiting_acceptance" and not issue["accepted"]
        assert issue["comments"][-1]["text"] == comment
        alpha = issue["runs"]["alpha"]["attempts"]
        beta = issue["runs"]["beta"]["attempts"]
        assert [item["review"]["verdict"] for item in alpha] == ["revise", "approve"]
        assert len(beta) == 1 and beta[0]["review"]["verdict"] == "approve"
        assert alpha[0]["candidate"] != alpha[1]["candidate"]
        send(b"\x1b[B\r")
        expect(alpha[0]["candidate"][:16])
        expect("t Tests", hidden=("a Accept",))
        send("t")
        expect("q Changes", visible=(alpha[0]["candidate"][:16], "PASS  alpha"), hidden=(alpha[1]["candidate"][:16],))
        send("q")
        expect("t Tests", hidden=("a Accept",))
        send("ayq")
        expect("› #1  alpha / 1")
        send(b"\x1b[B\rt")
        expect("q Changes", visible=(alpha[1]["candidate"][:16], "PASS  alpha"), hidden=(alpha[0]["candidate"][:16],))
        send("qq")
        expect("› #1  alpha / 2")
        assert ledger.read_bytes() == delivered
        send(b"\x1b[A\x1b[A\r")
        expect("#1 Delivery")
        expect(issue["final"][:16])
        expect("Two modules delivered and checked.")
        expect("a Accept")
        send(b"\x1b[B" * 22)
        expect("+alpha after")
        send("a")
        confirm_version(expect, "Accept delivery #1?", issue["final"], columns)
        send("yy")
        expect("Accepted delivery #1")
        finished = json.loads(ledger.read_bytes())
        assert len(finished["discussion_commands"]) == approval_count + 1
        assert finished["issues"][0]["accepted"] and finished["issues"][0]["final"] == issue["final"]
        leave()

    receipt = json.loads(subprocess.check_output([binary, "workspace", "receipt", "1"], cwd=repo, env=env))
    patch = base64.b64decode(receipt["patch"])
    assert len(receipt["tests"]) == 2
    assert {result["name"]: result["exit"] for result in receipt["tests"]} == {"alpha": 0, "beta": 0}
    assert subprocess.check_output([binary, "workspace", "patch", "1"], cwd=repo, env=env) == patch
    clone = root / "clone"
    git("clone", "-q", repo, clone, cwd=root)
    git("apply", "--check", "--whitespace=nowarn", "-", cwd=clone, data=patch)
    git("apply", "--whitespace=nowarn", "-", cwd=clone, data=patch)
    assert (clone / "new.txt").read_text() == "new artifact\n\n"
    assert (clone / "alpha.txt").read_text() == "alpha after\n"
    assert (clone / "beta.txt").read_text() == "beta after\n"
    assert not (clone / "old.txt").exists() and not (clone / "legacy.sh").exists()
    assert (clone / "scripts/maintain.sh").read_text(encoding="utf-8") == original["legacy.sh"]
    assert (clone / "scripts/maintain.sh").stat().st_mode & stat.S_IXUSR
    assert git("status", "--porcelain=v1", "-z") == source_status and git("ls-files", "--stage", "-z") == source_index
    for path, (contents, mode) in source_files.items():
        assert ((repo / path).read_bytes(), (repo / path).stat().st_mode) == (contents, mode), path
    print(json.dumps({"terminal": [columns, rows], "approval_rechecked_after_resize": True,
                      "approval_to_preview_ms": delivery_ms,
                      "parallel_fixture_workers": 2, "reviewed_candidates": 3, "passed_checks": 2,
                      "signed_receipts": 1, "git_patch_verified": True, "source_files_preserved": len(source_files),
                      "real_models": 0}))


if __name__ == "__main__":
    binary, agent, sandbox = (Path(value).resolve() for value in sys.argv[1:])
    for columns, rows in ((40, 20), (80, 24)):
        with tempfile.TemporaryDirectory(prefix="bean-tui-workflow-") as temp:
            run(binary, agent, sandbox, Path(temp), columns, rows)
