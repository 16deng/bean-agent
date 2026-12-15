"""Verify a plan's exact Issue and revision through the terminal approval flow."""

import fcntl
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile


terminal = runpy.run_path(str(Path(__file__).with_name("test-discussion-composer.py")))["terminal"]


def run(binary, root, columns, rows):
    env = {"PATH": os.environ["PATH"], "HOME": str(root / "home"), "TERM": "xterm"}
    Path(env["HOME"]).mkdir()
    repo = root / "project"
    subprocess.run(["git", "init", "-q", repo], env=env, check=True)

    def commit(title):
        subprocess.run(["git", "-C", repo, "-c", "user.name=Fixture",
                        "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-qm", title],
                       env=env, check=True)

    commit("fixture")
    calls = root / "calls"
    agent = root / "plan.py"
    agent.write_text(
        "import json, sys\nfrom pathlib import Path\n"
        "request = json.load(sys.stdin)\nassert request['role'] == 'planning'\n"
        "with Path(sys.argv[1]).open('a') as log: log.write(request['role'] + '\\n')\n"
        "plan = {'goal':'Freeze fixture plan', 'tickets':["
        "{'id':'first','title':'First change','brief':'Write example\\x1b]0;plan-title\\x07\\x1b[35m','agent':'lead',"
        "'write':['first.txt'],'checks':['unit']},"
        "{'id':'second','title':'Second change','brief':'Follow first','agent':'lead',"
        "'depends':['first'],'write':['second.txt'],'checks':['unit']}]}\n"
        "print(json.dumps({'session':'fixture-plan','text':json.dumps(plan)}))\n"
    )
    config = root / "config.json"
    config.write_text(json.dumps({"main": "lead", "reviewer": "lead",
                                  "checks": {"unit": {"argv": ["true"]}},
                                  "agents": {"lead": {"kind": "command", "command": sys.executable,
                                                      "args": [str(agent), str(calls)]}}}))
    state = root / "state"
    cli = [binary, "workspace", "--state", state]

    def bean(*args):
        return subprocess.check_output([*cli, *args], env=env, cwd=repo)

    bean("init", repo, config)
    ledger = state / "workspace.json"
    first = json.loads(bean("plan", "freeze for review"))

    def replace_ledger(data):
        replacement = ledger.with_suffix(".fixture")
        replacement.write_bytes(data)
        replacement.chmod(0o600)
        replacement.replace(ledger)

    def inbox(expect, send, issue):
        send(b"\t\t\t")
        expect(f"Review plan  #{issue['number']}")

    def plan_detail(expect, send, issue):
        send(b"\r")
        expect(f"Plan #{issue['number']} awaiting approval")
        width = columns - 1
        digest = issue["digest"]
        wrapped = "\n".join(digest[n:n + width] for n in range(0, len(digest), width))
        expect("a Approve", absent=("\x1b]0;plan-title", "\x1b[35m"),
               visible=("Goal: Freeze fixture plan", "Base:", "SHA-256", "\n" + wrapped + "\n",
                        "Tickets", "Agent: lead", 'Write: "first.txt"', "Depends:", "Checks: unit", "plan-title"),
               hidden=('"goal":',))

    def confirm(expect, send, issue):
        send("a")
        width = columns - 1
        digest = issue["digest"]
        wrapped = "\n".join(digest[n:n + width] for n in range(0, len(digest), width))
        expect("y Confirm  n Cancel", visible=(f"Approve plan #{issue['number']}?", "\n" + wrapped + "\n"))

    # Hold the scheduler while inspecting the approval transaction and its queued tasks.
    with open(state / "runner.lock", "wb", opener=lambda path, flags: os.open(path, flags, 0o600)) as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        controls = {}
        with terminal([*cli, "desk"], env, columns, repo, controls=controls) as (_, expect, send, leave):
            expect("Talk to lead")
            if rows != 20:
                controls["resize"](columns, rows)
                expect(f"\x1b[{rows - 2};3H")
            original = ledger.read_bytes()
            damaged = json.loads(original)
            del damaged["issues"][0]["number"]
            invalid = json.dumps(damaged).encode()
            replace_ledger(invalid)
            try:
                inbox(expect, send, {"number": 0})
                send(b"\r")
                expect("Plan changed. Reopen Inbox.", hidden=("a Approve",))
                send("ayq")
                expect("Review plan  #0")
                assert ledger.read_bytes() == invalid
            finally:
                replace_ledger(original)
            expect("Review plan  #1")
            plan_detail(expect, send, first)
            send(b"\x1b[B")
            expect("\x1b[4;1H")
            confirm(expect, send, first)
            send(b"\x10n")
            expect("a Approve", hidden=(first["digest"][:16],))
            assert ledger.read_bytes() == original

            confirm(expect, send, first)
            send(b"\x1by")
            expect("a Approve", hidden=(first["digest"][:16], "Approved plan"))
            assert ledger.read_bytes() == original

            confirm(expect, send, first)
            second = json.loads(bean("plan", "freeze for review"))
            assert second["number"] == 2 and second["digest"] == first["digest"]
            replaced = ledger.read_bytes()
            send("y")
            expect("Plan changed. Reopen Inbox.")
            assert ledger.read_bytes() == replaced
            send("q")
            expect("Review plan  #2")

            plan_detail(expect, send, second)
            confirm(expect, send, second)
            commit("new base")
            send("y")
            expect("Git HEAD changed")
            assert ledger.read_bytes() == replaced
            send("nq")
            expect("Review plan  #2")

            third = json.loads(bean("plan", "freeze for review"))
            before = json.loads(ledger.read_text())
            expect("Review plan  #3")
            plan_detail(expect, send, third)
            confirm(expect, send, third)
            with terminal([*cli, "desk"], env, columns, repo) as (_, second_expect, second_send, second_leave):
                second_expect("Talk to lead")
                inbox(second_expect, second_send, third)
                plan_detail(second_expect, second_send, third)
                confirm(second_expect, second_send, third)
                send("yy")
                expect("Approved plan #3")
                after = json.loads(ledger.read_text())
                receipts = after.pop("discussion_commands")
                assert len(receipts) == 1 and receipts[0]
                before["issues"][2].update(approved=True, phase="working",
                                           runs={task: {"status": "queued"} for task in ("first", "second")})
                assert after == before
                recorded = ledger.read_bytes()
                second_send("y")
                second_expect("Plan #3 already approved")
                assert ledger.read_bytes() == recorded
                second_leave()
            bean("approve", third["digest"])
            assert ledger.read_bytes() == recorded
            leave()

    assert calls.read_text().splitlines() == ["planning"] * 3
    print(json.dumps({"terminal": [columns, rows], "same_digest_replacement_refused": True,
                      "changed_git_head_refused": True, "unnumbered_plan_refused": True, "cancel_restored_scroll": True,
                      "queued_tasks": ["first", "second"], "approval_receipts": len(receipts),
                      "structured_plan_and_safe_controls": True, "real_models": 0}))


if __name__ == "__main__":
    for columns, rows in ((40, 20), (80, 24)):
        with tempfile.TemporaryDirectory(prefix="bean-plan-approval-") as temp:
            run(Path(sys.argv[1]).resolve(), Path(temp), columns, rows)
