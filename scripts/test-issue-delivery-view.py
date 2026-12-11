"""Browse and confirm a frozen final delivery from its Issue in a real PTY."""

import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile


fixture = runpy.run_path(str(Path(__file__).with_name("test-delivery-acceptance.py")))
terminal, await_json = fixture["terminal"], fixture["await_json"]
final_candidate, write_state = fixture["final_candidate"], fixture["write_state"]
narrow_target = fixture["narrow_target"]
UP, DOWN = b"\x1b[A", b"\x1b[B"
MENU, ESC = b"\x10", b"\x1b"
DELIVERY = "Delivery, checks and diff"


def paste(send, text):
    send(b"\x1b[200~" + text.encode() + b"\x1b[201~")


def from_issue_menu(expect, send):
    send(MENU)
    expect("Esc Back", visible=(DELIVERY,))
    send(DOWN * 3)
    expect("› " + DELIVERY)
    send(b"\r")


def run(binary, root, columns, rows):
    env = {"PATH": os.environ["PATH"], "HOME": str(root / "home"), "TERM": "xterm"}
    Path(env["HOME"]).mkdir()
    repo = root / "project"
    subprocess.run(["git", "init", "-q", repo], env=env, check=True)
    source = repo / "README.md"
    source.write_text("original tracked bytes\n", encoding="utf-8")
    subprocess.run(["git", "-C", repo, "add", "README.md"], env=env, check=True)
    subprocess.run(["git", "-C", repo, "-c", "user.name=Fixture", "-c",
                    "user.email=fixture@example.test", "commit", "-qm", "fixture"], env=env, check=True)
    config = root / "config.json"
    config.write_text(json.dumps({"main": "lead", "reviewer": "lead",
                                  "checks": {"unit": {"argv": ["true"]}},
                                  "agents": {"lead": {"kind": "command", "command": "false"}}}))
    state = root / "state"
    cli = [binary, "workspace", "--state", state]
    subprocess.run([*cli, "init", repo, config], env=env, cwd=repo, check=True,
                   stdout=subprocess.DEVNULL)
    ledger_path = state / "workspace.json"
    ledger = json.loads(ledger_path.read_text())
    first = {"number": 1, "digest": "plan-1", "phase": "draft", "plan": {"goal": "First issue"},
             "comments": [{"text": "First discussion anchor\nAnother first line"}]}
    second = final_candidate(state, 2, "second-check")
    second.update(plan={"goal": "Second issue"}, summary="Second delivery summary")
    ledger["issues"] = [first, second]
    write_state(ledger_path, ledger)
    draft = "ayqpd\n草案 e\u0301尾"
    draft_file = state / "issue-2-draft.json"
    caret = f"\x1b[{rows - 2};9H"
    controls = {}

    def select_issues(expect, send):
        send(MENU)
        expect("Esc Back", hidden=(DELIVERY,))
        send(DOWN + b"\r")
        expect("#2  awaiting_acceptance")

    with terminal([*cli, "desk"], env, columns, repo, controls=controls,
                  controlling=sys.platform == "linux") as (_, expect, send, leave):
        expect("Talk to lead")
        if rows != 20:
            controls["resize"](columns, rows)
        expect(f"\x1b[{rows - 2};3H")
        ledger = await_json(ledger_path, lambda value: "accepted" in value["issues"][1])
        original = ledger_path.read_bytes()

        select_issues(expect, send)
        send(b"\r")
        expect("#2 Issue message")
        send("ayqpd")
        expect("> ayqpd")
        paste(send, "\n草案 e\u0301尾")
        expect("> 草案 e\u0301尾")
        send(b"\x1b[D")
        expect(caret)
        paste(send, "\x10")
        expect("Paste contains invalid UTF-8", hidden=("Go to", DELIVERY))
        await_json(draft_file, lambda value: value["text"] == draft and
                   value["cursor"] == len(draft.removesuffix("尾").encode()))
        saved_draft = draft_file.read_bytes()

        from_issue_menu(expect, send)
        expect("#2 Delivery")
        expect("a Accept", visible=(second["final"][:16], '"output": "second-check"', "+second-check patch"),
               hidden=("#1 Delivery", "First discussion anchor"))
        send(DOWN * (3 if columns == 40 else 2))
        expect("\x1b[4;1HSecond delivery summary")

        with terminal([*cli, "desk"], env, columns, repo) as (_, other_expect, other_send, other_leave):
            other_expect("Talk to lead")
            select_issues(other_expect, other_send)
            other_send(b"\r")
            other_expect("#2 Issue discussion")
            other_expect("open discussion draft: workspace opera", hidden=("> 草案 e\u0301尾",))
            other_leave()

        controls["resize"](22, 8)
        expect("#2 Delivery")
        send("a")
        expect("y Confirm  n Cancel", visible=narrow_target(2, second["final"]))
        paste(send, "y")
        controls["resize"](22, 4)
        expect("n Cancel", visible=("Resize to confirm",), hidden=("y Confirm",))
        send("y")
        controls["resize"](columns, rows)
        expect("a Review  n Cancel", visible=("Accept delivery #2?", second["final"][:16]), hidden=("y Confirm",))
        assert ledger_path.read_bytes() == original
        send("n")
        expect("\x1b[4;1HSecond delivery summary")
        send(ESC)
        expect(caret, visible=("#2 Issue message", "> 草案 e\u0301尾"))
        assert draft_file.read_bytes() == saved_draft and ledger_path.read_bytes() == original

        from_issue_menu(expect, send)
        expect("a Accept")
        send("a")
        expect("y Confirm  n Cancel", visible=(second["final"][:16],))
        replacement = {**ledger["issues"][1], **final_candidate(state, 2, "replacement-check")}
        ledger["issues"][1] = replacement
        changed = write_state(ledger_path, ledger)
        controls["resize"](columns, rows + 1)
        expect("a Review  n Cancel", visible=(second["final"][:16],), hidden=(replacement["final"][:16],))
        send("a")
        expect("y Confirm  n Cancel", visible=(second["final"][:16],))
        send("y")
        expect("Delivery changed. Reopen delivery.", hidden=("a Accept",))
        assert ledger_path.read_bytes() == changed
        controls["resize"](columns, rows)
        expect("#2 Delivery")
        send("q")
        expect(caret, visible=("#2 Issue message", "> 草案 e\u0301尾"))

        send(b"\x07q" + DOWN + b"\r")
        expect("#1 Issue message", hidden=("> 草案 e\u0301尾",))
        send(b"\x07")
        expect("#1 Issue discussion  Ctrl+P Menu")
        send(DOWN * 2)
        discussion_anchor = "\x1b[4;1HFirst discussion anchor"
        expect(discussion_anchor)
        from_issue_menu(expect, send)
        expect("No final delivery for #1", visible=(DELIVERY,), hidden=("+replacement-check patch",))
        send(ESC)
        expect(discussion_anchor)
        assert ledger_path.read_bytes() == changed

        first = {**ledger["issues"][0], **final_candidate(state, 1, "first-check", exit_code=1)}
        ledger["issues"][0] = first
        two_deliveries = write_state(ledger_path, ledger)
        from_issue_menu(expect, send)
        expect("#1 Delivery")
        expect("a Accept", visible=(first["final"][:16], '"exit": 1', "+first-check patch"),
               hidden=("+replacement-check patch",))
        send("ay")
        expect("the final test suite did not pass")
        assert ledger_path.read_bytes() == two_deliveries
        send("nq")
        expect(discussion_anchor)
        send("p")
        expect("#1 Plan  Ctrl+P Menu")
        send(DOWN * 3)
        plan_anchor = '\x1b[4;1H  "number": 1,'
        expect(plan_anchor)
        from_issue_menu(expect, send)
        expect("#1 Delivery")
        send("q")
        expect(plan_anchor)
        send("q")
        expect(discussion_anchor)
        send(b"q" + UP + b"\r")
        expect(caret, visible=("#2 Issue message", "> 草案 e\u0301尾"))

        from_issue_menu(expect, send)
        expect("#2 Delivery")
        expect("a Accept", visible=(replacement["final"][:16], "+replacement-check patch"),
               hidden=("+first-check patch",))
        send("y")
        paste(send, "a")
        assert ledger_path.read_bytes() == two_deliveries
        send("a")
        expect("y Confirm  n Cancel", visible=("Accept delivery #2?", replacement["final"][:16]))
        send("y")
        expect("Accepted delivery #2")
        recorded = ledger_path.read_bytes()
        actual, expected = json.loads(recorded), json.loads(two_deliveries)
        receipts = actual.pop("discussion_commands")
        expected["issues"][1].update(phase="accepted", accepted=True)
        assert actual == expected and len(receipts) == 1 and receipts[0]
        send("q")
        expect(caret, visible=("#2 Issue message", "> 草案 e\u0301尾"))
        from_issue_menu(expect, send)
        expect("↑↓ Read  q Back", visible=("#2 Delivery", "+replacement-check patch"), hidden=("a Accept",))
        send("ayq")
        expect(caret, visible=("#2 Issue message", "> 草案 e\u0301尾"))
        leave()

    assert ledger_path.read_bytes() == recorded and draft_file.read_bytes() == saved_draft
    assert source.read_text() == "original tracked bytes\n"
    print(json.dumps({"terminal": [columns, rows], "issue_digests_and_checks_isolated": True,
                      "composer_lease_held": True, "caret_and_read_anchors_restored": True,
                      "no_final_refused": True, "resize_requires_review": True, "stale_final_refused": True,
                      "failed_tests_refused": True, "recorded_receipts": len(receipts), "real_models": 0}))


if __name__ == "__main__":
    for width, height in ((40, 20), (80, 24)):
        with tempfile.TemporaryDirectory(prefix="bean-issue-delivery-view-") as temp:
            run(Path(sys.argv[1]).resolve(), Path(temp), width, height)
