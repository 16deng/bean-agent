"""Exercise the native app-server protocol through a Linux BeanAgent PTY."""

import json
import os
import re
import runpy
import subprocess
import sys
import tempfile
import time
from collections import Counter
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
thread = f"fixture-thread-{os.getpid()}"
turns = 0

def emit(**payload):
    print(json.dumps(payload, ensure_ascii=False), flush=True)

def event(method, **params):
    emit(method=method, params={"threadId": thread, "turnId": turn, **params})

def wait(marker):
    deadline = time.monotonic() + 15
    while not marker.exists():
        if time.monotonic() > deadline:
            raise RuntimeError("timed out waiting for the PTY fixture")
        time.sleep(0.02)

for line in sys.stdin:
    packet = json.loads(line)
    method, params = packet["method"], packet.get("params", {})
    if REUSE:
        with (ROOT / "wire.jsonl").open("a", encoding="utf-8") as log:
            log.write(json.dumps({"thread": thread, "pid": os.getpid(), "bytes": len(line.encode()),
                                  "packet": packet}) + "\n")
    if method == "initialize":
        emit(id=packet["id"], result={})
    elif method == "thread/start":
        if (ROOT / "hold-start").exists():
            (ROOT / "held-start.json").write_text('{"waiting": true}')
            wait(ROOT / "release-start")
        emit(id=packet["id"], result={"thread": {"id": thread}, "model": "fixture-model"})
    elif method == "turn/start":
        assert params["threadId"] == thread
        turns += 1
        turn = f"fixture-turn-{turns}"
        text = params["input"][0]["text"]
        request = json.loads(text) if turns == 1 else None
        if request and request["role"] == "planning":
            emit(id=packet["id"], result={"turn": {"id": turn}})
            plan = {"goal": "Concurrent issue fixture", "tickets": [{
                "id": "task", "title": "Fixture", "brief": "Write an example",
                "agent": "lead", "read": [], "write": ["example.txt"], "checks": ["fixture"],
            }]}
            event("item/completed", item={"id": "plan", "type": "agentMessage", "text": json.dumps(plan)})
            event("turn/completed", turn={"id": turn, "status": "completed"})
            continue
        body = request["discussion"][-1]["text"] if request else text
        if REUSE:
            if body == "uncertain message":
                sys.exit()
            emit(id=packet["id"], result={"turn": {"id": turn}})
            if body == FIRST:
                event("item/agentMessage/delta", itemId="message", delta="fixture first delta")
                wait(ROOT / "finish")
            event("item/completed", item={"id": "message", "type": "agentMessage", "text": "reply to " + body})
            event("turn/completed", turn={"id": turn, "status": "completed"})
            continue
        success = body == FIRST
        assert success or body in (SECOND, LEAVE)
        with (ROOT / "requests.jsonl").open("a", encoding="utf-8") as log:
            log.write(json.dumps(body, ensure_ascii=False) + "\n")
        emit(id=packet["id"], result={"turn": {"id": turn}})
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
            event("turn/completed", turn={"id": turn, "status": "completed"})
        elif body == SECOND:
            event("item/agentMessage/delta", itemId="message", delta="中断片段")
            wait(ROOT / "fail")
            event("turn/completed", turn={"id": turn, "status": "failed"})
        else:
            (ROOT / "active.pid").write_text(str(os.getpid()))
            event("item/agentMessage/delta", itemId="message", delta="退出前的片段")
            wait(ROOT / "never-finish")
'''


def setup(binary, root, first, second, final="", quit_early="", *, reuse=False):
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
        + f"LEAVE = {quit_early!r}\nREUSE = {reuse!r}\n"
        + APP_SERVER
    )
    peer.chmod(0o700)
    repo = root / "repo"
    subprocess.run(["git", "init", "-q", repo], check=True, env=env)
    if reuse:
        (repo / "README.md").write_text("approved project fixture v1\n")
        (repo / "private.md").write_text("unselected synthetic material\n")
        subprocess.run(["git", "add", "README.md", "private.md"], check=True, cwd=repo, env=env)
    commit(repo, env)
    config = root / "config.json"
    config.write_text(json.dumps({
        "main": "lead", "reviewer": "lead", "checks": {"fixture": {"argv": ["true"]}},
        "agents": {"lead": {"kind": "codex", "command": str(peer)}},
        "context": ["README.md"] if reuse else [],
    }))
    initialized = subprocess.check_output([binary, "workspace", "init", ".", config], env=env, cwd=repo)
    return env, repo, Path(json.loads(initialized)["workspace"])


def commit(repo, env):
    subprocess.run(["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test",
                    "commit", "--allow-empty", "-qm", "fixture"], check=True, env=env, cwd=repo)


def run(binary, root, columns):
    first = "请打开增量"
    second = "并发草稿e\u0301\n下一行"
    final = "完整回复\n首段e\u0301和后续正文。\n```go\n\treturn 42\n```\n" + "长" * 48 + "末尾"
    quit_early = "回复期间退出"
    env, repo, state = setup(binary, root, first, second, final, quit_early)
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


def run_reuse(binary, root, columns):
    first, second = "first ordinary message", "second ordinary message"
    env, repo, state = setup(binary, root, first, second, reuse=True)
    history, draft = state / "workspace.json", state / "discussion-draft.json"
    log = root / "wire.jsonl"
    (root / "other").mkdir()
    subprocess.run(["git", "init", "-q", root / "other"], check=True, env=env)
    wrong = subprocess.run([binary], env={**env, "BEAN_WORKSPACE": str(state)}, cwd=root / "other",
                           capture_output=True, text=True, timeout=5)
    assert wrong.returncode and "belongs to a different Git repository" in wrong.stderr, wrong
    assert not log.exists()

    def wire():
        return [json.loads(line) for line in log.read_text().splitlines()]

    def rows():
        return json.loads(history.read_text())["discussion"]

    def messages():
        return [row for row in wire() if row["packet"]["method"] == "turn/start"]

    def verify_seed(row, expected, material):
        seed = json.loads(row["packet"]["params"]["input"][0]["text"])
        assert [entry["text"] for entry in seed["discussion"]] == expected
        assert all("context_scope" not in entry and "reply_pending" not in entry
                   for entry in seed["discussion"])
        assert seed["files"] == {"README.md": material + "\n"}
        assert "unselected synthetic material" not in json.dumps(seed)

    controls = {}
    with terminal([binary], env, columns, repo, controls=controls, controlling=True) as (_, expect, send, leave):
        if columns == 80:
            controls["resize"](80, 24)
        expect("Ctrl+J Newline")
        send(first + "\r")
        expect("fixture first delta")
        concurrent = subprocess.run([binary, "workspace", "discuss", "foreign concurrent message"],
                                    env=env, cwd=repo, capture_output=True, text=True, timeout=5)
        assert concurrent.returncode and "workspace operation is already running" in concurrent.stderr, concurrent
        assert [row["text"] for row in rows()] == [first]
        (root / "finish").touch()
        expect("reply to " + first)
        send(second + "\r")
        expect("reply to " + second)

        first_wire, second_wire = messages()
        method_counts = Counter(row["packet"]["method"] for row in wire())
        assert method_counts == {"initialize": 1, "initialized": 1, "thread/start": 1, "turn/start": 2}
        thread = first_wire["thread"]
        assert second_wire["thread"] == thread and second_wire["pid"] == first_wire["pid"]
        assert second_wire["packet"]["params"] == {
            "environments": [], "input": [{"type": "text", "text": second}], "threadId": thread,
        }
        verify_seed(first_wire, [first], "approved project fixture v1")
        assert second_wire["bytes"] < first_wire["bytes"]
        assert [row["session"] for row in rows() if row["role"] == "main"] == [thread, thread]
        assert all(not row.get("reply_pending") for row in rows())

        send("uncertain message\r")
        expect("Message saved; follow-up failed")
        assert rows()[-1]["text"] == "uncertain message" and rows()[-1]["reply_pending"]
        assert len(messages()) == 3 and messages()[-1]["thread"] == thread
        send("new after loss\r")
        expect("reply to new after loss")
        verify_seed(messages()[-1], [first, "reply to " + first, second, "reply to " + second, "new after loss"],
                    "approved project fixture v1")
        assert messages()[-1]["thread"] != thread

        # Change one authority input at each width. The original draft must
        # survive the refusal, and the second Enter must start a new thread.
        material = "approved project fixture v1"
        if columns == 40:
            material = "approved project fixture v2"
            (repo / "README.md").write_text(material + "\n")
            subprocess.run(["git", "add", "README.md"], check=True, cwd=repo, env=env)
            commit(repo, env)
        else:
            subprocess.run([binary, "workspace", "use-model", "lead", "replacement-fixture-model"],
                           cwd=repo, env=env, check=True, stdout=subprocess.DEVNULL)
        previous_rows = rows()
        send("kept draft\r")
        expect("Codex session changed or ended")
        assert await_json(draft, lambda value: value["text"] == "kept draft")["cursor"] == len("kept draft")
        assert len(messages()) == 4 and rows() == previous_rows
        send("\r")
        expect("reply to kept draft")
        assert len(messages()) == 5 and messages()[-1]["thread"] != messages()[-2]["thread"]
        verify_seed(messages()[-1], ["kept draft"], material)
        if columns == 80:
            launches = [row["packet"]["params"] for row in wire() if row["packet"]["method"] == "thread/start"]
            assert launches[-1]["model"] == "replacement-fixture-model"
            auth = Path(env["CODEX_HOME"]) / "auth.json"
            before = auth.stat()
            auth.write_text("[]")
            os.utime(auth, ns=(before.st_atime_ns, before.st_mtime_ns))
            after = auth.stat()
            assert (after.st_mtime_ns, after.st_ino, after.st_size, after.st_mode) == (
                before.st_mtime_ns, before.st_ino, before.st_size, before.st_mode)
            assert before.st_ctime_ns != after.st_ctime_ns
            send("after auth change\r")
            expect("Codex session changed or ended")
            assert await_json(draft, lambda value: value["text"] == "after auth change")["cursor"] == 17
            assert len(messages()) == 5
            send("\r")
            expect("reply to after auth change")
            assert len(messages()) == 6 and messages()[-1]["thread"] != messages()[-2]["thread"]
            verify_seed(messages()[-1], ["after auth change"], material)
        leave()

    before_reopen = messages()[-1]["thread"]
    last = "after auth change" if columns == 80 else "kept draft"
    with terminal([binary], env, columns, repo, controlling=True) as (_, expect, send, leave):
        expect("New Codex session")
        expect("Ctrl+J Newline")
        send("same scope after reopen\r")
        expect("reply to same scope after reopen")
        assert messages()[-1]["thread"] != before_reopen
        verify_seed(messages()[-1], [last, "reply to " + last, "same scope after reopen"], material)
        leave()

    for pid in {row["pid"] for row in wire()}:
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            pass
        else:
            raise AssertionError(f"app server {pid} outlived its frontend")
    assert not list((Path(env["XDG_CACHE_HOME"]) / "bean-agent").glob("codex-*"))
    assert not list(root.glob("bean-agent-call-*"))
    print(json.dumps({"columns": columns, "rows": 20 if columns == 40 else 24, "thread": thread,
                      "first_two_methods": method_counts, "turn_bytes": [first_wire["bytes"], second_wire["bytes"]],
                      "wrong_project": "refused", "concurrent_owner": "refused", "lost_ack": "no replay",
                      "changed_scope": "git HEAD" if columns == 40 else "model and same-mtime auth rewrite",
                      "reopened_history": "settled and same scope only", "real_models": 0}))


def run_startup_guard(binary, root):
    env, repo, state = setup(binary, root, "unused first", "unused second", reuse=True)
    log = root / "wire.jsonl"
    history, draft = state / "workspace.json", state / "discussion-draft.json"
    (root / "hold-start").touch()
    body = "draft during startup"
    with terminal([binary], env, 80, repo, controlling=True) as (_, expect, send, leave):
        expect("Ctrl+J Newline")
        send(body + "\r")
        await_json(root / "held-start.json", lambda value: value["waiting"])
        subprocess.run([binary, "workspace", "use-model", "lead", "new-startup-model"],
                       cwd=repo, env=env, check=True, stdout=subprocess.DEVNULL)
        (root / "release-start").touch()
        expect("Codex session changed or ended")
        assert await_json(draft, lambda value: value["text"] == body)["cursor"] == len(body)
        assert not json.loads(history.read_text()).get("discussion")
        assert [json.loads(line)["packet"]["method"] for line in log.read_text().splitlines()] == [
            "initialize", "initialized", "thread/start",
        ]
        send("\r")
        expect("reply to " + body)
        assert [row["text"] for row in json.loads(history.read_text())["discussion"]] == [body, "reply to " + body]
        assert len([line for line in log.read_text().splitlines()
                    if json.loads(line)["packet"]["method"] == "turn/start"]) == 1
        leave()
    print(json.dumps({"changed_scope_during_startup": "kept draft", "turns_before_confirmation": 0,
                      "turns_after_confirmation": 1, "real_models": 0}))


def run_startup_cancel(binary, root):
    env, repo, state = setup(binary, root, "unused first", "unused second", reuse=True)
    log = root / "wire.jsonl"
    history, draft = state / "workspace.json", state / "discussion-draft.json"
    (root / "hold-start").touch()
    before = history.read_bytes()
    with terminal([binary], env, 80, repo, controlling=True) as (_, expect, send, leave):
        expect("Ctrl+J Newline")
        send("cancel during startup\r")
        await_json(root / "held-start.json", lambda value: value["waiting"])
        retained = draft.read_bytes()
        send(b"\x7f")
        expect("Saving message · Ctrl+C cancels")
        leave()
    assert history.read_bytes() == before and draft.read_bytes() == retained
    packets = [json.loads(line) for line in log.read_text().splitlines()]
    assert [row["packet"]["method"] for row in packets] == ["initialize", "initialized", "thread/start"]
    try:
        os.kill(packets[-1]["pid"], 0)
    except ProcessLookupError:
        pass
    else:
        raise AssertionError("canceled App Server survived workbench exit")
    print(json.dumps({"canceled_during_startup": "kept draft", "native_server_exited": True,
                      "turn_starts": 0, "real_models": 0}))


if __name__ == "__main__":
    for columns in (40, 80):
        with tempfile.TemporaryDirectory(prefix="bean-native-stream-") as temp:
            run(Path(sys.argv[1]).resolve(), Path(temp), columns)
        with tempfile.TemporaryDirectory(prefix="bean-native-reuse-") as temp:
            run_reuse(Path(sys.argv[1]).resolve(), Path(temp), columns)
    with tempfile.TemporaryDirectory(prefix="bean-native-startup-") as temp:
        run_startup_guard(Path(sys.argv[1]).resolve(), Path(temp))
    with tempfile.TemporaryDirectory(prefix="bean-native-cancel-") as temp:
        run_startup_cancel(Path(sys.argv[1]).resolve(), Path(temp))
    print("PASS: native delta, responsive editor, multiline history, failed turn, and frontend cleanup at 40 and 80 columns")
