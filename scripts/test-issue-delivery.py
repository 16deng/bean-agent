"""Exercise issue delivery over the Codex app-server protocol in a real PTY."""

import json
import os
import runpy
import subprocess
import sys
import tempfile
from pathlib import Path


composer = runpy.run_path(str(Path(__file__).with_name("test-discussion-composer.py")))
terminal, await_json = composer["terminal"], composer["await_json"]

APP_SERVER = r'''
import json
import os
import sys
import time
from pathlib import Path

if sys.argv[1] == "--version":
    print("codex synthetic-app-server")
    sys.exit()
if sys.argv[1] == "sandbox":
    if "/bin/cat" in sys.argv:
        assert Path(sys.argv[-1]).name == "public.txt"
        sys.stdout.buffer.write(Path(sys.argv[-1]).read_bytes())
    else:
        print("DENIED")
    sys.exit()
assert sys.argv[1] == "app-server"

def emit(**payload):
    print(json.dumps(payload, ensure_ascii=False), flush=True)

def event(method, **params):
    emit(method=method, params={"threadId": thread, "turnId": turn, **params})

def finish(text, foreign=None):
    event("item/completed", item={"id": "reply", "type": "agentMessage", "text": text})
    if foreign is not None:
        event("item/completed", threadId="stale-thread", item={"id": "old", "type": "agentMessage", "text": foreign})
        event("item/completed", turnId="stale-turn", item={"id": "old", "type": "agentMessage", "text": foreign})
    event("turn/completed", turn={"id": turn, "status": "completed"})

def wait(name):
    deadline = time.monotonic() + 12
    while not (ROOT / name).exists():
        if time.monotonic() > deadline:
            raise RuntimeError("timed out waiting for the PTY fixture")
        time.sleep(0.02)

def log(name, obj):
    with (ROOT / name).open("a", encoding="utf-8") as stream:
        stream.write(json.dumps(obj, ensure_ascii=False) + "\n")

thread, turn = f"thread-{os.getpid()}", f"turn-{os.getpid()}"
for line in sys.stdin:
    packet = json.loads(line)
    method, params = packet["method"], packet.get("params", {})
    if method == "initialize":
        emit(id=packet["id"], result={})
    elif method == "thread/start":
        assert params["dynamicTools"] == [] and params["ephemeral"]
        emit(id=packet["id"], result={"thread": {"id": thread}, "model": "fixture"})
    elif method == "turn/start":
        assert params["threadId"] == thread
        request = json.loads(params["input"][0]["text"])
        emit(id=packet["id"], result={"turn": {"id": turn}})
        if request["role"] == "planning":
            goal = request["discussion"][-1]["text"]
            task = "a" if goal == "Issue A" else "b"
            plan = {"goal": goal, "tickets": [{"id": task, "title": "Task " + task.upper(),
                    "brief": "Fixture task", "agent": "worker-" + task,
                    "write": ["README.md"], "checks": ["fixture"]}]}
            finish(json.dumps(plan))
            continue
        if request["role"] == "review":
            # Leave independent review pending after the candidate is stored.
            continue
        assert request["role"] == "development"
        assert request["issue"] == 2 and request["ticket"]["id"] == "a"
        attempt = request["attempt"]
        assert attempt == 1 or (MODE == "lost_reply" and attempt == 2)
        assert "issue_reply" in request["instructions"]
        assert not any(note["text"] == MESSAGE for note in request.get("comments", []))
        log("worker.jsonl", {"thread": thread, "turn": turn, "request": request})
    elif method == "turn/steer":
        msg = json.loads(params["input"][0]["text"])["bean_issue_message"]
        log("steer.jsonl", {"thread": thread, "turn": turn, **msg})
        assert attempt == 1, "the previous attempt's input must not be replayed"
        assert params["threadId"] == thread and params["expectedTurnId"] == turn
        assert set(params) == {"threadId", "expectedTurnId", "input"}
        assert msg["text"] == MESSAGE and msg["id"]
        wait("ack")
        if MODE == "rejected":
            emit(id=packet["id"], error={"code": -32600, "message": "fixture busy"})
        elif MODE != "lost_ack":
            emit(id=packet["id"], result={"turnId": turn})
        wait("finish")
        if MODE == "lost_reply":
            sys.exit()
        # These are foreign events, even when their JSON claims the message ID.
        foreign = json.dumps({"changes": [], "issue_reply": {"id": msg["id"], "text": "foreign reply"}})
        # An unauthorized patch in this synthetic response remains subject to
        # the ordinary worktree approval checks independently of the reply.
        if MODE == "reply":
            result = {"changes": [{"path": "outside.txt", "content": "outside approval"}],
                      "issue_reply": {"id": msg["id"], "text": RESPONSE}}
        else:
            result = {"changes": [{"path": "README.md", "content": "valid candidate\n"}]}
            if MODE == "malformed_reply":
                result["issue_reply"] = {"id": msg["id"], "text": ["not a reply string"]}
        finish(json.dumps(result, ensure_ascii=False), foreign)
    else:
        assert method == "initialized", method
'''

CHECK_LAUNCHER = r'''#!/usr/bin/python3
import sys
from pathlib import Path

args = sys.argv[1:]
command = args[args.index("--") + 1:]
assert "--unshare-all" in args
if command != ["/bin/sh", "-c", "test -d /work && test -c /work/.git"]:
    assert command == ["/bin/true"]
    work = Path(args[args.index("/work") - 1])
    assert (work / "README.md").read_text() == "valid candidate\n"
    print("Fixed check read the candidate from the temporary worktree")
'''


def run(binary, root, mode, columns, height):
    message = "请确认这个任务"
    response = "A 任务已经核对"
    local = "只存本地，不发送"
    env = {
        "HOME": str(root / "home"), "CODEX_HOME": str(root / "codex"),
        "XDG_CACHE_HOME": str(root / "cache"), "PATH": "/usr/bin:/bin",
        "TMPDIR": str(root), "LANG": "C.UTF-8", "TERM": "xterm",
    }
    for key in ("HOME", "CODEX_HOME", "XDG_CACHE_HOME"):
        Path(env[key]).mkdir(mode=0o700)
    (Path(env["CODEX_HOME"]) / "auth.json").write_text("{}")
    peer = root / "codex-fixture"
    peer.write_text("#!/usr/bin/python3\nfrom pathlib import Path\n"
                    + f"ROOT = Path({str(root)!r})\nMODE = {mode!r}\nMESSAGE = {message!r}\nRESPONSE = {response!r}\n"
                    + APP_SERVER)
    peer.chmod(0o700)
    checks = root / "fixed-check-launcher"
    checks.write_text(CHECK_LAUNCHER)
    checks.chmod(0o700)
    repo = root / "repo"
    subprocess.run(["git", "init", "-q", repo], env=env, check=True)
    source = repo / "README.md"
    source.write_text("original file\n")
    subprocess.run(["git", "-C", repo, "add", "README.md"], env=env, check=True)
    subprocess.run(["git", "-C", repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test",
                    "commit", "-qm", "fixture"], env=env, check=True)
    config = root / "config.json"
    config.write_text(json.dumps({
        "main": "lead", "reviewer": "lead", "sandbox": str(checks),
        "checks": {"fixture": {"argv": ["/bin/true"]}},
        "agents": {name: {"kind": "codex", "command": str(peer)} for name in ("lead", "worker-a", "worker-b")},
    }))

    def bean(*args):
        return json.loads(subprocess.check_output([binary, "workspace", *args], cwd=repo, env=env, timeout=10))

    state = Path(bean("init", ".", config)["workspace"])
    issue_b, issue_a = bean("plan", "Issue B"), bean("plan", "Issue A")
    assert [issue_b["number"], issue_a["number"]] == [1, 2]
    subprocess.run([binary, "workspace", "approve", issue_a["digest"]],
                   cwd=repo, env=env, check=True, timeout=10, stdout=subprocess.DEVNULL)
    ledger = state / "workspace.json"
    draft = state / "issue-2-draft.json"
    transcript = bytearray()
    caret = f"\x1b[{height - 2};3H"

    def open_issue(expect, send, number):
        if number == 1:
            send(b"\x1b[B\x1b[B")
        send(b"\r")
        expect(f"#{number} Issue message")
        expect(caret, visible=("Enter Save", "Ctrl+S Send to active Agent", "\n> \n"))

    def send_message(expect, send, number, text, key=b"\x13"):
        send(text)
        expect("> " + text)
        send(key)
        expect(f"Message saved to issue #{number}")
        expect(caret, visible=(f"#{number} Issue message", "\n> \n"))

    def delivery(value, issue=2, index=0):
        notes = [note["delivery"] for note in value["issues"][issue - 1].get("comments", []) if "delivery" in note]
        return notes[index] if len(notes) > index else {}

    controls = {}
    with terminal([binary], env, columns, repo, transcript, controls=controls, controlling=True) as (_, expect, send, leave):
        controls["resize"](columns, height)
        expect("Talk to lead")
        active = await_json(ledger, lambda v: "issue_turn" in v["issues"][1]["runs"].get("a", {}))
        scope = active["issues"][1]["runs"]["a"]["issue_turn"]
        send(b"\t")
        expect("#2  working")
        open_issue(expect, send, 1)
        send_message(expect, send, 1, "只留在 B")
        saved = await_json(ledger, lambda v: delivery(v, 1).get("status") == "saved")
        assert saved["issues"][0]["comments"][0]["text"] == "只留在 B"
        assert not (root / "steer.jsonl").exists()
        send(b"\x07")
        expect("#1 Issue discussion")
        send(b"q\x1b[A\x1b[A")
        expect("#2  working")
        open_issue(expect, send, 2)
        if mode == "reply":
            send_message(expect, send, 2, local, key=b"\r")
            local_note = json.loads(ledger.read_text())["issues"][1]["comments"][0]
            assert local_note["text"] == local and "delivery" not in local_note
            assert not (root / "steer.jsonl").exists()
        send_message(expect, send, 2, message)
        checking = await_json(ledger, lambda v: delivery(v).get("status") == "sending")
        old = delivery(checking)
        assert old["target"] == scope and old["attempt"] == 1
        delivered_note = next(note for note in checking["issues"][1]["comments"] if note.get("delivery") == old)
        assert delivered_note["ticket"] == "a"
        if mode == "reply":
            send_message(expect, send, 2, "忙碌时的第二条")
            busy = await_json(ledger, lambda v: delivery(v, index=1).get("status") == "saved")
            assert delivery(busy, index=1)["reason"] == "This turn already has an issue message"
        (root / "ack").touch()
        if mode in ("reply", "lost_reply", "malformed_reply"):
            await_json(ledger, lambda v: delivery(v).get("status") == "received")
            expect("Codex received")
            expect(caret, visible=("#2 Issue message", "Codex received", "\n> \n"))
        elif mode == "rejected":
            await_json(ledger, lambda v: delivery(v).get("status") == "rejected")
            expect("Delivery failed")
        else:
            await_json(ledger, lambda v: delivery(v).get("status") == "needs_check")
            expect("Delivery unconfirmed")
        (root / "finish").touch()
        candidate_expected = mode in ("rejected", "lost_ack", "malformed_reply")
        run_status = "reviewing" if candidate_expected else "needs_check"
        final = await_json(ledger, lambda v: v["issues"][1]["runs"]["a"]["status"] in (run_status, "needs_check"))
        task_run = final["issues"][1]["runs"]["a"]
        assert task_run["status"] == run_status, task_run.get("reason")
        expected = {"reply": "received", "lost_reply": "reply_needs_check",
                    "lost_ack": "needs_check", "rejected": "rejected", "malformed_reply": "reply_needs_check"}[mode]
        assert delivery(final)["status"] == expected, final["issues"][1]["comments"]
        assert delivery(final).get("reply") == (response if mode == "reply" else None)
        if candidate_expected:
            candidate = json.loads((state / "deliveries/2/a/1/candidate.json").read_text())
            assert candidate["changes"] == [{"path": "README.md", "content": "valid candidate\n"}]
            assert candidate["session"] == scope["thread"]
            assert candidate["tests"] == [{"name": "fixture", "exit": 0,
                                           "output": "Fixed check read the candidate from the temporary worktree\n"}]
        if mode == "reply":
            expect(response)
            expect(caret, visible=("#2 Issue message", "Codex received", "Task Agent reply", response, "\n> \n"),
                   hidden=("foreign reply", "只留在 B"))
        if mode == "malformed_reply":
            expect("Codex received · reply needs check")
            expect(caret, visible=("#2 Issue message",), hidden=("Task Agent reply",))
        assert "issue_turn" not in final["issues"][1]["runs"]["a"]
        leave()

    assert b"foreign reply" not in transcript
    # Re-create the exact saved draft left by a disconnect after the ledger
    # commit. The real editor recognizes its existing ID when it is reopened.
    draft.write_text(json.dumps({"text": message, "cursor": len(message.encode()), "message_id": old["id"]}))
    draft.chmod(0o600)
    replacement = mode == "lost_reply"
    if replacement:
        subprocess.run([binary, "workspace", "retry", "a", "Fixture old process exited"],
                       cwd=repo, env=env, check=True, timeout=10)
    with terminal([binary], env, columns, repo, controls=controls, controlling=True) as (_, expect, send, leave):
        controls["resize"](columns, height)
        expect("Talk to lead")
        if replacement:
            reopened = await_json(ledger, lambda v: "issue_turn" in v["issues"][1]["runs"]["a"])
            assert reopened["issues"][1]["runs"]["a"]["issue_turn"] != scope
            assert reopened["issues"][1]["runs"]["a"]["attempts"][-1]["number"] == 2
        send(b"\t")
        expect("#2  working")
        open_issue(expect, send, 2)
        assert json.loads(draft.read_text())["text"] == ""
        send(b"\x13")
        expect("Enter a message")
        leave()

    again = json.loads(ledger.read_text())
    assert delivery(again)["status"] == expected and delivery(again).get("reply") == delivery(final).get("reply")
    assert again["discussion"] == final["discussion"]
    assert again["issues"][0]["comments"] == final["issues"][0]["comments"]
    assert len(again["issues"][1]["comments"]) == len(final["issues"][1]["comments"])
    calls = [json.loads(row) for row in (root / "steer.jsonl").read_text().splitlines()]
    assert calls == [{**scope, "id": old["id"], "text": message}], calls
    workers = [json.loads(row) for row in (root / "worker.jsonl").read_text().splitlines()]
    assert [worker["request"]["attempt"] for worker in workers] == ([1, 2] if replacement else [1])
    assert source.read_text() == "original file\n" and not (repo / "outside.txt").exists()
    print(json.dumps({"mode": mode, "terminal": [columns, height], "status": expected, "steers": len(calls),
                      "resident_editor": True, "enter_saved_without_sending": mode == "reply",
                      "reply": mode == "reply", "valid_candidate": candidate_expected,
                      "replacement_attempt": replacement, "synthetic_app_server": True}))


if __name__ == "__main__":
    cases = (("reply", 40, 20), ("reply", 80, 24), ("lost_reply", 80, 24), ("lost_ack", 40, 20),
             ("rejected", 80, 24), ("malformed_reply", 80, 24))
    for mode, columns, height in cases:
        with tempfile.TemporaryDirectory(prefix="bean-issue-live-") as temp:
            run(Path(sys.argv[1]).resolve(), Path(temp), mode, columns, height)
