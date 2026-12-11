"""Exercise the native app-server protocol through a Linux BeanAgent PTY."""

import json
import os
import re
import runpy
import subprocess
import sys
import tempfile
import time
from pathlib import Path


composer = runpy.run_path(str(Path(__file__).with_name("test-discussion-composer.py")))
terminal, await_json = composer["terminal"], composer["await_json"]
CLEAR = b"\x1b[H\x1b[2J"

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
    # Only the selected fixture is read. The denial result is synthetic.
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
    emit(method=method, params={"threadId": "fixture-thread", "turnId": "fixture-turn", **params})

def wait(marker):
    deadline = time.monotonic() + 15
    while not marker.exists():
        if time.monotonic() > deadline:
            raise RuntimeError("timed out waiting for the PTY fixture")
        time.sleep(0.02)

for line in sys.stdin:
    packet = json.loads(line)
    method, params = packet["method"], packet.get("params", {})
    if method == "initialize":
        emit(id=packet["id"], result={})
    elif method == "thread/start":
        emit(id=packet["id"], result={"thread": {"id": "fixture-thread"}, "model": "fixture-model"})
    elif method == "turn/start":
        assert params["threadId"] == "fixture-thread"
        request = json.loads(params["input"][0]["text"])
        if request["role"] == "planning":
            emit(id=packet["id"], result={"turn": {"id": "fixture-turn"}})
            plan = {"goal": "Concurrent issue fixture", "tickets": [{
                "id": "task", "title": "Fixture", "brief": "Write an example",
                "agent": "lead", "read": [], "write": ["example.txt"], "checks": ["fixture"],
            }]}
            event("item/completed", item={"id": "plan", "type": "agentMessage", "text": json.dumps(plan)})
            event("turn/completed", turn={"id": "fixture-turn", "status": "completed"})
            continue
        body = request["discussion"][-1]["text"]
        success = body == FIRST
        assert success or body in (SECOND, LEAVE)
        with (ROOT / "requests.jsonl").open("a", encoding="utf-8") as log:
            log.write(json.dumps(body, ensure_ascii=False) + "\n")
        emit(id=packet["id"], result={"turn": {"id": "fixture-turn"}})
        event("item/agentMessage/delta", threadId="unrelated", itemId="message", delta="unrelated text")
        if success:
            for index in range(160):
                event("item/started", item={"id": str(index), "type": "commandExecution",
                      "status": "inProgress", "command": "hidden fixture command"})
            event("item/agentMessage/delta", itemId="message", delta="首段e")
            wait(ROOT / "extend-preview")
            event("item/agentMessage/delta", itemId="message", delta="\u0301\x1b[31m片段")
            wait(ROOT / "finish")
            event("item/completed", item={"id": "message", "type": "agentMessage", "text": FINAL})
            event("turn/completed", turn={"id": "fixture-turn", "status": "completed"})
        elif body == SECOND:
            event("item/agentMessage/delta", itemId="message", delta="中断片段")
            wait(ROOT / "fail")
            event("turn/completed", turn={"id": "fixture-turn", "status": "failed"})
        else:
            (ROOT / "active.pid").write_text(str(os.getpid()))
            event("item/agentMessage/delta", itemId="message", delta="退出前的片段")
            wait(ROOT / "never-finish")
'''


def run(binary, root, columns):
    first = "请打开增量"
    second = "并发草稿e\u0301\n下一行"
    final = "完整回复\n首段e\u0301和后续正文。\n```go\n\treturn 42\n```\n" + "长" * 48 + "末尾"
    quit_early = "回复期间退出"
    env = {
        "HOME": str(root / "home"), "CODEX_HOME": str(root / "codex"),
        "XDG_CACHE_HOME": str(root / "cache"), "PATH": "/usr/bin:/bin",
        "TMPDIR": str(root), "LANG": "C.UTF-8", "TERM": "xterm",
    }
    for key in ("HOME", "CODEX_HOME", "XDG_CACHE_HOME"):
        Path(env[key]).mkdir()
    (Path(env["CODEX_HOME"]) / "auth.json").write_text("{}")
    peer = root / "codex-fixture"
    peer.write_text(
        "#!/usr/bin/python3\nfrom pathlib import Path\n"
        + f"ROOT = Path({str(root)!r})\nFIRST = {first!r}\nSECOND = {second!r}\nFINAL = {final!r}\n"
        + f"LEAVE = {quit_early!r}\n"
        + APP_SERVER
    )
    peer.chmod(0o700)
    repo = root / "repo"
    subprocess.run(["git", "init", "-q", repo], check=True, env=env)
    subprocess.run(["git", "-C", repo, "-c", "user.name=Fixture", "-c",
                    "user.email=fixture@example.test", "commit", "--allow-empty", "-qm", "fixture"],
                   check=True, env=env)
    config = root / "config.json"
    config.write_text(json.dumps({
        "main": "lead", "reviewer": "lead", "checks": {"fixture": {"argv": ["true"]}},
        "agents": {"lead": {"kind": "codex", "command": str(peer)}},
    }))
    initialized = subprocess.check_output([binary, "workspace", "init", ".", config], env=env, cwd=repo)
    state = Path(json.loads(initialized)["workspace"])
    history, draft = state / "workspace.json", state / "discussion-draft.json"
    subprocess.run([binary, "workspace", "plan", "Prepare the Issue fixture"], env=env, cwd=repo,
                   check=True, stdout=subprocess.DEVNULL)
    initial_discussion = json.loads(history.read_text())["discussion"]

    def replies():
        discussion = json.loads(history.read_text())["discussion"]
        assert discussion[:len(initial_discussion)] == initial_discussion
        return [row["text"] for row in discussion[len(initial_discussion):]]

    transcript, controls = bytearray(), {}
    preview = "首段e\u0301 [31m片段"
    with terminal([binary], env, columns, repo, transcript, controls=controls) as (_, expect, send, leave):
        expect("Talk to lead")
        expect("Ctrl+J Newline")
        expect("\x1b[18;3H", visible=("\n> \n", "Tab Switch"))
        assert transcript.count(CLEAR) == 1
        send(first + "\r")
        expect("Main Agent · Command running")
        expect("首段e")
        expect("\x1b[18;3H", visible=("\n> \n",))
        extended_at = time.monotonic()
        (root / "extend-preview").touch()
        update = expect(preview) + expect("\x1b[18;3H", visible=("\n> \n", preview))
        preview_ms = round(1000 * (time.monotonic() - extended_at), 1)
        changed_row = re.fullmatch(rb"\x1b\[(\d+);1H" + re.escape(preview.encode()) + rb"\x1b\[K\x1b\[18;3H", update)
        assert changed_row is not None and 2 < int(changed_row[1]) < 18, update
        assert transcript.count("Main Agent · Command running".encode()) <= 5
        assert replies() == [first]
        controls["resize"](columns, 24)
        resized = expect(preview) + expect("\x1b[22;3H", visible=(preview, "\n> \n", "Ctrl+J Newline"))
        assert resized.startswith(CLEAR) and resized.count(CLEAR) == 1, resized
        send(b"\t\r")
        expect("#1 Issue message", absent=("Command running", "首段e"))
        expect("\x1b[22;3H", visible=("#1 Issue message", "No comments yet", "\n> \n"),
               hidden=("Command running", "首段e"))
        send(b"\x07")
        expect("#1 Issue discussion", absent=("Command running", "首段e"))
        expect("\x1b[7;36H", visible=("#1 Issue discussion", "i Write"), hidden=("Command running", "首段e"))
        send("i")
        expect("#1 Issue message", absent=("Command running", "首段e"))
        send("任务内追加")
        expect("> 任务内追加")
        expect("\x1b[22;13H", visible=("#1 Issue message", "> 任务内追加"), hidden=("Command running", "首段e"))
        send("\r")
        expect("Message saved to issue #1", absent=("Command running", "首段e"))
        expect("\x1b[22;3H", visible=("#1 Issue message", "任务内追加", "\n> \n"),
               hidden=("Command running", "首段e", "> 任务内追加"))
        assert json.loads(history.read_text())["issues"][0]["comments"][0]["text"] == "任务内追加"
        assert replies() == [first]
        send(b"\x07m")
        expect(preview)
        expect("Ctrl+J Newline")
        expect("\x1b[22;3H", visible=(preview, "\n> \n"))
        pasted_at = time.monotonic()
        send(b"\x1b[200~" + second.encode() + b"\x1b[201~")
        expect("> 下一行")
        expect("\x1b[22;9H", visible=(preview, "> 下一行"))
        paste_ms = round(1000 * (time.monotonic() - pasted_at), 1)
        send(b"\r")
        expect("Wait for the current reply")
        saved = await_json(draft, lambda value: value["text"] == second)
        assert saved["cursor"] == len(second.encode())
        assert len((root / "requests.jsonl").read_text().splitlines()) == 1
        final_rows = 20 if columns == 40 else 24
        if final_rows == 20:
            controls["resize"](columns, final_rows)
            expect("\x1b[18;9H", visible=(preview, "> 下一行"))
        finished_at = time.monotonic()
        (root / "finish").touch()
        await_json(history, lambda value: len(value["discussion"]) == len(initial_discussion) + 2)
        assert replies() == [first, final]
        expect("末尾")
        expect(f"\x1b[{final_rows - 2};9H", visible=("完整回复", "首段e\u0301和后续正文。", "```go", "    return 42", "末尾", "> 下一行"),
               hidden=(preview, "Wait for the current reply", "Command running"))
        completed_ms = round(1000 * (time.monotonic() - finished_at), 1)
        assert await_json(draft, lambda value: value["text"] == second)["cursor"] == len(second.encode())
        send(b"\x07")
        expect("完整回复")
        send(b"\r")
        expect("> 下一行")
        send(b"\r")
        expect("中断片段")
        send(b"\x07\x1b[B\x1b[B\r")
        expect("首段e\u0301和后续正文。")
        (root / "fail").touch()
        expect("Message saved; follow-up failed")
        leave()
    assert transcript.count(CLEAR) == (3 if final_rows == 20 else 2)
    assert replies() == [first, final, second]
    assert [json.loads(line) for line in (root / "requests.jsonl").read_text().splitlines()] == [first, second]
    for suppressed in (b"hidden fixture command", b"unrelated text", b"\x1b[31m"):
        assert suppressed not in transcript
    with terminal([binary], env, columns, repo) as (_, expect, send, leave):
        expect("Talk to lead")
        expect("Ctrl+J Newline")
        send(quit_early + "\r")
        expect("退出前的片段")
        pid = int((root / "active.pid").read_text())
        leave()
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        pass
    else:
        raise AssertionError("app server outlived its frontend")
    assert not list((Path(env["XDG_CACHE_HOME"]) / "bean-agent").glob("codex-*"))
    assert not list(root.glob("bean-agent-call-*"))
    assert replies() == [first, final, second, quit_early]
    print(json.dumps({"columns": columns, "preview_row": int(changed_row[1]), "preview_delta_bytes": len(update),
                      "preview_ms": preview_ms, "paste_ms": paste_ms, "completed_reply_ms": completed_ms,
                      "full_clears": transcript.count(CLEAR), "completed_reply_rows": final_rows,
                      "resident_cursor_rows": [18, 22, final_rows - 2],
                      "issue_cursor": [22, 13], "real_models": 0}))


if __name__ == "__main__":
    for columns in (40, 80):
        with tempfile.TemporaryDirectory(prefix="bean-native-stream-") as temp:
            run(Path(sys.argv[1]).resolve(), Path(temp), columns)
    print("PASS: native delta, responsive editor, multiline history, failed turn, and frontend cleanup at 40 and 80 columns")
