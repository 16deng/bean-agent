"""Check explicit acceptance of a frozen delivery in a real workbench PTY."""

import base64
import hashlib
import json
import os
from pathlib import Path
import runpy
import signal
import subprocess
import sys
import tempfile
import time


fixture = runpy.run_path(str(Path(__file__).with_name("test-discussion-composer.py")))
terminal, await_json = fixture["terminal"], fixture["await_json"]
CLEAR = "\x1b[H\x1b[2J"


def final_candidate(state, number, name, exit_code=0):
    plan = f"plan-{number}"
    patch = base64.b64encode(f"+{name} patch\n".encode()).decode()
    raw = json.dumps({"plan": plan, "ticket": "integration", "attempt": 1,
                      "changes": None, "patch": patch,
                      "tests": [{"name": "unit", "exit": exit_code, "output": name + " log"}]},
                     separators=(",", ":")).encode()
    file = state / "deliveries" / str(number) / "integration" / "1" / "candidate.json"
    file.parent.mkdir(parents=True, exist_ok=True)
    file.write_bytes(raw)
    return {"number": number, "digest": plan, "approved": True,
            "phase": "awaiting_acceptance", "final": hashlib.sha256(raw).hexdigest()}


def write_state(file, state):
    temporary = file.with_suffix(".tmp")
    temporary.write_text(json.dumps(state), encoding="utf-8")
    temporary.chmod(0o600)
    temporary.replace(file)
    return file.read_bytes()


def narrow_target(number, digest):
    split_digest = "\n".join(digest[start:start + 21] for start in range(0, len(digest), 21))
    return f"Accept delivery #{number}?", "\n" + split_digest + "\n"


def run(binary, root, columns):
    env = {"PATH": os.environ["PATH"], "HOME": str(root / "home"), "TERM": "xterm"}
    Path(env["HOME"]).mkdir()
    repo = root / "project"
    subprocess.run(["git", "init", "-q", repo], env=env, check=True)
    source = repo / "README.md"
    source.write_text("original tracked bytes\n", encoding="utf-8")
    subprocess.run(["git", "-C", repo, "add", "README.md"], env=env, check=True)
    subprocess.run(["git", "-C", repo, "-c", "user.name=Fixture", "-c",
                    "user.email=fixture@example.test", "commit", "-qm", "fixture"],
                   env=env, check=True)
    config = root / "config.json"
    config.write_text(json.dumps({"main": "lead", "reviewer": "lead",
                                  "checks": {"unit": {"argv": ["true"]}},
                                  "agents": {"lead": {"kind": "command", "command": "false"}}}))
    state = root / "state"
    cli = [binary, "workspace", "--state", state]
    subprocess.run([*cli, "init", repo, config], env=env, cwd=repo, check=True,
                   stdout=subprocess.DEVNULL)
    file = state / "workspace.json"
    ledger = json.loads(file.read_text())
    first = final_candidate(state, 1, "failing", exit_code=1)
    second = final_candidate(state, 2, "old")
    ledger["issues"] = [first, second]
    write_state(file, ledger)

    controls = {}
    rows = 20 if columns == 40 else 24
    controlling = sys.platform == "linux"
    round_trip_us = []
    with terminal([*cli, "desk"], env, columns, repo, controls=controls, controlling=controlling) as (proc, expect, send, leave):
        expect("Talk to lead")
        if rows != 20:
            controls["resize"](columns, rows)
        ledger = await_json(file, lambda value: "accepted" in value["issues"][1])
        original = file.read_bytes()
        send(b"\t\t\t")
        expect("Accept delivery  #2")
        send(b"\r")
        expect("#2 Delivery")
        expect(second["final"][:16])
        expect("+old patch")
        expect("a Accept", visible=("1 passed",), hidden=("old log",))
        # Scroll once so cancel must restore the existing detail position.
        send(b"\x1b[B")
        expect("a Accept")
        send("t")
        expect("#2 Tests")
        expect("q Changes", visible=("PASS  unit  (exit 0)", "old log", second["final"][:16]),
               hidden=("a Accept", "+old patch"))
        send("ayq")
        expect("a Accept", visible=("+old patch",), hidden=("old log", second["final"][:16]))
        assert file.read_bytes() == original
        controls["resize"](22, 8)
        expect(CLEAR)
        expect("#2 Delivery")
        send("a")
        target = narrow_target(2, second["final"])
        expect("y Confirm  n Cancel", visible=target)
        expect("\x1b[6;20H")
        if controlling:
            for stopped in (True, False):
                if stopped:
                    proc.send_signal(signal.SIGSTOP)
                    _, status = os.waitpid(proc.pid, os.WUNTRACED)
                    assert os.WIFSTOPPED(status), status
                start = time.monotonic_ns()
                try:
                    controls["resize"](22, 4)
                    send("y")
                    controls["resize"](22, 8)
                finally:
                    if stopped:
                        proc.send_signal(signal.SIGCONT)
                round_trip_us.append(round((time.monotonic_ns() - start) / 1000, 1))
                try:
                    repaint = expect("a Review  n Cancel", visible=target, hidden=("y Confirm",))
                except AssertionError:
                    assert file.read_bytes() == original, "queued confirmation changed the ledger before re-review"
                    raise
                assert CLEAR.encode() in repaint, repaint
                send("ya")
                expect("y Confirm  n Cancel", visible=target)
                expect("\x1b[6;20H")
                assert file.read_bytes() == original
        controls["resize"](22, 4)
        expect("n Cancel", visible=("Resize to confirm",), hidden=("y Confirm",))
        send("yn")
        expect("#2 Delivery")
        controls["resize"](columns, rows)
        expect("+old patch", absent=(second["final"][:16],))
        expect("a Accept")
        assert file.read_bytes() == original

        send("a")
        expect("y Confirm  n Cancel")
        send(b"\x1b[200~y\x1b[201~n")
        expect("+old patch", absent=(second["final"][:16],))
        expect("a Accept")
        assert file.read_bytes() == original

        send("a")
        expect("y Confirm  n Cancel")
        replacement = final_candidate(state, 2, "replacement")
        ledger["issues"][1] = replacement
        changed = write_state(file, ledger)
        controls["resize"](columns, rows + 1)
        expect("a Review  n Cancel", visible=(second["final"][:16],), hidden=(replacement["final"][:16], "y Confirm"))
        send("a")
        expect("y Confirm  n Cancel", visible=(second["final"][:16],), hidden=(replacement["final"][:16],))
        send("y")
        expect("Delivery changed. Reopen Inbox.")
        assert file.read_bytes() == changed
        send("q")
        expect("Accept delivery  #2")
        controls["resize"](columns, rows)
        expect(CLEAR)
        expect("Accept delivery  #2")

        send(b"\x1b[B\r")
        expect("#1 Delivery")
        expect("a Accept", visible=("1 failed",), hidden=("failing log",))
        send("t")
        expect("#1 Tests")
        expect("q Changes", visible=("FAIL  unit  (exit 1)", "failing log", first["final"][:16]),
               hidden=("old log",))
        send("q")
        expect("a Accept")
        send("a")
        expect("Accept delivery #1?")
        send("y")
        expect("the final test suite did not pass")
        assert file.read_bytes() == changed
        send("n")
        expect("#1 Delivery")
        controls["resize"](22, 6)
        expect(CLEAR)
        expect("#1 Delivery")
        send("a")
        expect("y Confirm  n Cancel", visible=narrow_target(1, first["final"]))
        send("y")
        expect("a Review  n Cancel")
        expect("\x1b[4;19H", visible=("Accept delivery #1?", "the final test suite \ndid not pass"),
               hidden=("y Confirm",))
        send("ya")
        expect("y Confirm  n Cancel", visible=narrow_target(1, first["final"]))
        assert file.read_bytes() == changed
        send("n")
        expect("#1 Delivery")
        controls["resize"](columns, rows)
        expect(CLEAR)
        expect("#1 Delivery")
        send("q\x1b[A")
        expect("› Accept delivery  #2")

        send(b"\r")
        expect(replacement["final"][:16])
        expect("+replacement patch")
        expected = json.loads(subprocess.check_output([*cli, "status"], env=env, cwd=repo))
        send("a")
        expect("y Confirm  n Cancel")
        controls["resize"](columns, rows + 1)
        expect("a Review  n Cancel", visible=("Accept delivery #2?", replacement["final"][:16]), hidden=("y Confirm",))
        send("ya")
        expect("y Confirm  n Cancel", visible=("Accept delivery #2?", replacement["final"][:16]))
        assert file.read_bytes() == changed
        with terminal([*cli, "desk"], env, columns, repo) as (_, second_expect, second_send, second_leave):
            second_expect("Talk to lead")
            second_send(b"\t\t\t\r")
            second_expect("#2 Delivery")
            second_expect(replacement["final"][:16])
            second_expect("a Accept")
            second_send("a")
            second_expect("y Confirm  n Cancel")

            send("yyay")
            expect("Accepted delivery #2")
            accepted = json.loads(file.read_text())
            receipts = accepted.pop("discussion_commands")
            assert len(receipts) == 1 and receipts[0]
            expected["issues"][1].update(phase="accepted", accepted=True)
            assert accepted == expected
            recorded = file.read_bytes()

            second_send("y")
            second_expect("Delivery #2 already accepted")
            assert file.read_bytes() == recorded
            second_leave()
        send(b"q\x1b[B\r")
        expect("+replacement patch")
        expect("t Tests", absent=("a Accept",))
        send("t")
        expect("q Changes", visible=("replacement log", replacement["final"][:16]), hidden=("old log", "a Accept"))
        send("q")
        expect("t Tests", visible=("+replacement patch",), hidden=("replacement log", "a Accept"))
        send("ay")
        leave()
    assert file.read_bytes() == recorded
    assert (repo / "README.md").read_text() == "original tracked bytes\n"
    print(json.dumps({"columns": columns, "rows": rows, "controlling_pty": controlling,
                      "stopped_and_running_round_trip_us": round_trip_us,
                      "complete_digest_at_22x8": True, "confirm_blocked_at_22x4": True,
                      "failed_test_feedback_at_22x6": True, "explicit_review_after_resize": True,
                      "cancel_preserves_view": True, "stale_refused": True,
                      "failed_tests_refused": True, "recorded_receipts": len(receipts)}))


if __name__ == "__main__":
    for width in (40, 80):
        with tempfile.TemporaryDirectory(prefix="bean-accept-pty-") as tmp:
            run(Path(sys.argv[1]).resolve(), Path(tmp), width)
