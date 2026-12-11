"""Exercise the Git workbench composer with a real PTY and a fixed agent."""

import argparse
from contextlib import contextmanager
import errno
import fcntl
import json
import os
from pathlib import Path
import pty
import re
import select
import struct
import subprocess
import sys
import tempfile
import termios
import time


def painted_rows(screen):
    # Replay the workbench's row writes from the latest full clear.
    frame = screen.rsplit(b"\x1b[H\x1b[2J", 1)[-1]
    initial = frame.split(b"\x1b", 1)[0]
    rows = dict(enumerate(initial.split(b"\r\n"), 1))
    for row, text, erase in re.findall(rb"\x1b\[(\d+);1H([^\x1b]*)(\x1b\[K)?", frame):
        if text or erase:
            rows[int(row)] = text
    return rows


def painted_text(screen):
    rows = painted_rows(screen)
    return b"\n".join(rows[row] for row in sorted(rows))


@contextmanager
def terminal(argv, env, columns, cwd, transcript=None, controls=None, controlling=False):
    master, slave = pty.openpty()

    def resize(columns, rows):
        fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", rows, columns, 0, 0))

    resize(columns, 20)
    if controls is not None:
        controls["resize"] = resize
    original = termios.tcgetattr(slave)

    def claim_terminal():
        os.setsid()
        fcntl.ioctl(0, termios.TIOCSCTTY, 0)
        assert os.tcgetpgrp(0) == os.getpgrp()

    proc = subprocess.Popen(argv, cwd=cwd, stdin=slave, stdout=slave, stderr=slave, env=env,
                            preexec_fn=claim_terminal if controlling else None)
    screen = bytearray() if transcript is None else transcript
    offset = 0

    def expect(text, *, absent=(), visible=(), hidden=()):
        nonlocal offset
        wanted = text.encode()
        deadline = time.monotonic() + 8
        while True:
            found = screen.find(wanted, offset)
            if found >= 0:
                section = screen[offset:found + len(wanted)]
                assert all(value.encode() not in section for value in absent), section
                offset = found + len(wanted)
                if visible or hidden:
                    painted = painted_text(screen[:offset])
                    assert all(value.encode() in painted for value in visible), painted
                    assert all(value.encode() not in painted for value in hidden), painted
                return bytes(section)
            left = deadline - time.monotonic()
            if left <= 0 or not select.select([master], [], [], left)[0]:
                raise AssertionError(f"missing {text!r} in {screen[-2400:]!r}")
            try:
                chunk = os.read(master, 16384)
            except OSError as error:
                if error.errno == errno.EIO:
                    chunk = b""
                else:
                    raise
            assert chunk, screen[-2400:]
            screen.extend(chunk)

    def send(value):
        buf = memoryview(value if isinstance(value, bytes) else value.encode())
        while buf:
            buf = buf[os.write(master, buf):]

    def exit_normally():
        send(b"\x03")
        # Read the final screen while the child is still alive. A controlling
        # PTY can otherwise wait for output to drain during terminal teardown.
        cleanup = expect("\x1b[?1049l")
        assert b"\x1b[?2004l" in cleanup
        assert proc.wait(timeout=8) == 0
        # A restored canonical tty must accept input in the next foreground
        # program. This also clears Darwin's transient PENDIN flag.
        send(b"restore-probe\r")
        assert select.select([slave], [], [], 2)[0], "restored terminal did not accept a line"
        assert os.read(slave, 128) == b"restore-probe\n", "terminal line processing was not restored"
        actual = termios.tcgetattr(slave)
        assert actual == original, f"terminal attributes differ: before={original!r}, after={actual!r}"

    try:
        expect("\x1b[?2004h")
        yield proc, expect, send, exit_normally
    finally:
        if proc.poll() is None:
            proc.kill()
            proc.wait(timeout=8)
        os.close(master)
        os.close(slave)


def await_json(path, match):
    deadline = time.monotonic() + 8
    while time.monotonic() < deadline:
        if path.exists():
            data = json.loads(path.read_text())
            if match(data):
                return data
        time.sleep(0.025)
    raise AssertionError(f"unmatched persisted record: {path.name}")


def check_plan_action(frontend, env, repository, state_file, draft_file, plan_reads, plan_gate):
    bodies = (
        "请拟一份变更方案 e\u0301\n保留现有接口。",
        "/approve 这里是要分析的文字",
    )
    next_draft = "下一条草稿"

    def recorded_requests():
        if not plan_reads.exists():
            return []
        return json.loads(plan_reads.read_text())

    for index, (columns, rows, body) in enumerate(zip((40, 80), (20, 24), bodies), 1):
        controls = {}
        original = state_file.read_bytes()
        plan_gate.unlink(missing_ok=True)
        draft_file.unlink(missing_ok=True)
        with terminal(frontend, env, columns, repository, controls=controls) as (_, expect, send, leave):
            expect("Talk to lead")
            if rows != 20:
                controls["resize"](columns, rows)
            expect(f"\x1b[{rows - 2};3H")

            def select_plan():
                send(b"\x10" + b"\x1b[B" * 3)
                expect("› Draft plan from input")

            select_plan()
            send(b"\r")
            expect("Enter a message")
            assert state_file.read_bytes() == original
            assert recorded_requests() == list(bodies[:index - 1])
            send(b"\x1b[200~" + body.encode() + b"\x1b[201~")
            preview = "> " + body.splitlines()[-1]
            expect(preview)
            select_plan()
            send(b"\x1b")
            expect(preview)
            assert state_file.read_bytes() == original
            assert recorded_requests() == list(bodies[:index - 1])

            select_plan()
            send(b"\r")
            expect("Main Agent · drafting plan")
            await_json(plan_reads, lambda requests: requests == list(bodies[:index]))
            send(next_draft)
            expect("> " + next_draft)
            select_plan()
            send(b"\r")
            expect("Wait for the current reply")
            assert recorded_requests() == list(bodies[:index])
            plan_gate.touch()
            expect("Draft plan saved. Review in Inbox.", visible=("> " + next_draft,))
            send(b"\x10\x1b[B\x1b[B\r")
            expect(f"Review plan  #{index}")
            send(b"\r")
            expect(f"Plan #{index} awaiting approval")
            send(b"\x10\r")
            expect("> " + next_draft)
            leave()

        result = json.loads(state_file.read_text())
        assert len(result["issues"]) == index and result["issues"][-1]["phase"] == "draft"
        assert result["discussion"][-1]["text"] == body
        assert json.loads(draft_file.read_text())["text"] == next_draft
    print(json.dumps({"plan_action_columns": [40, 80], "exact_planning_requests": 2,
                      "cancelled_and_empty_requests": 0, "draft_retained_during_plan": True,
                      "plans_awaiting_approval": 2, "real_models": 0}))


def run(binary, root, project_entry):
    env = {**os.environ, "HOME": str(root / "home"), "TERM": "xterm"}
    env.pop("OPENAI_API_KEY", None)
    env.pop("BEAN_WORKSPACE", None)
    Path(env["HOME"]).mkdir()
    repository = root / "repository"
    subprocess.run(["git", "init", "-q", repository], env=env, check=True)
    source = repository / "README.md"
    source.write_text("pinned original bytes\n")
    subprocess.run(["git", "-C", repository, "add", "."], env=env, check=True)
    subprocess.run(["git", "-C", repository, "-c", "user.name=Fixture",
                    "-c", "user.email=fixture@example.test", "commit", "-qm", "fixture"],
                   env=env, check=True)
    reads = root / "received.jsonl"
    plan_reads = root / "plans.json"
    plan_gate = root / "allow-plan"
    agent = root / "agent.py"
    agent.write_text(
        "import json, sys, time\n"
        "from pathlib import Path\n"
        "request = json.load(sys.stdin)\n"
        "assert all('message_id' not in entry for entry in request['discussion'])\n"
        "body = request['discussion'][-1]['text']\n"
        "if request['role'] == 'planning':\n"
        "    records = Path(sys.argv[2])\n"
        "    previous = json.loads(records.read_text()) if records.exists() else []\n"
        "    staged = records.with_suffix('.tmp')\n"
        "    staged.write_text(json.dumps([*previous, body], ensure_ascii=False))\n"
        "    staged.replace(records)\n"
        "    gate = Path(sys.argv[3])\n"
        "    deadline = time.monotonic() + 8\n"
        "    while not gate.exists() and time.monotonic() < deadline:\n"
        "        time.sleep(0.02)\n"
        "    assert gate.exists()\n"
        "    ticket = {'id': 'fixture', 'title': 'Fixture', 'brief': 'Keep the interface',\n"
        "              'agent': 'lead', 'write': ['README.md'], 'checks': ['fixture']}\n"
        "    plan = {'goal': 'Keep the interface', 'tickets': [ticket]}\n"
        "    print(json.dumps({'session': 'fixture-plan', 'text': json.dumps(plan)}))\n"
        "    sys.exit(0)\n"
        "with Path(sys.argv[1]).open('a') as output:\n"
        "    output.write(json.dumps(body, ensure_ascii=False) + '\\n')\n"
        "if body == 'fixture response fails':\n"
        "    sys.exit(7)\n"
        "print(json.dumps({'session': 'fixed', 'text': 'fixture reply'}))\n"
    )
    config = root / "config.json"
    config.write_text(json.dumps({
        "main": "lead", "reviewer": "lead", "context": ["README.md"],
        "checks": {"fixture": {"argv": ["true"]}},
        "agents": {"lead": {"kind": "command", "command": sys.executable,
                            "args": [str(agent), str(reads), str(plan_reads), str(plan_gate)]}},
    }))
    state = root / "state"
    argv = [str(binary), "workspace", "--state", str(state)]
    if project_entry:
        initialized = subprocess.check_output(
            [binary, "workspace", "init", ".", config], env=env, cwd=repository, text=True)
        state = Path(json.loads(initialized)["workspace"])
        frontend = [str(binary)]
    else:
        subprocess.run([*argv, "init", str(repository), str(config)], env=env, check=True,
                       stdout=subprocess.DEVNULL)
        frontend = [*argv, "desk"]
    state_file = state / "workspace.json"
    draft_file = state / "discussion-draft.json"
    original = "  /approve literal specimen\n" + "长中文" * 120 + "\n```go\n\treturn 安好\n```\n结尾e\u0301❌"
    draft = original.removesuffix("e\u0301❌") + "好了\n待保存"

    controls = {}
    with terminal(frontend, env, 40, repository, controls=controls) as (_, expect, send, leave):
        expect("Talk to lead")
        expect("Ctrl+J Newline")
        send(b"\x1b[200~" + original.encode() + b"\x1b[201~")
        expect("结尾e\u0301❌")
        send(b"\x1b[D\x7f\x1b[3~" + "好了\n待保存".encode())
        expect("> 待保存")
        expect("\x1b[18;9H")
        controls["resize"](80, 24)
        expect("> 待保存")
        expect("\x1b[22;9H")
        controls["resize"](40, 20)
        expect("\x1b[18;9H")
        await_json(draft_file, lambda value: value["text"] == draft)
        send(b"\t")
        expect("↑↓ Navigate")
        send(b"\t" * 5)
        expect("> 待保存")
        expect("\x1b[18;9H")
        original_ledger = state_file.read_bytes()
        send(b"\x10")
        expect("Go to")
        expect("Esc Back", visible=("› Main conversation", "Issues", "Inbox"))
        send(b"\x1b[B")
        expect("› Issues")
        cancelled_at = time.monotonic()
        send(b"\x1b")
        expect("> 待保存")
        expect("\x1b[18;9H", hidden=("Go to",))
        menu_cancel_ms = round(1000 * (time.monotonic() - cancelled_at), 1)
        send(b"\x10\x1b[B")
        expect("› Issues")
        send(b"\x1b\r")
        expect("> 待保存")
        expect("\x1b[18;9H", hidden=("Go to",))
        assert state_file.read_bytes() == original_ledger and not reads.exists()
        send(b"\x10")
        expect("Go to")
        send(b"\x1b")
        split_at = time.monotonic()
        # Split the sequence across reads with room for host scheduling inside
        # the parser's 150 ms inter-byte deadline.
        time.sleep(0.03)
        menu_split_ms = round(1000 * (time.monotonic() - split_at), 1)
        send(b"[B")
        try:
            expect("› Issues", visible=("Go to",), hidden=("[B",))
        except AssertionError as error:
            raise AssertionError(f"split arrow after {menu_split_ms} ms: {error}") from error
        send(b"\x1b[")
        time.sleep(0.03)
        send(b"\x1b[B")
        expect("› Inbox", visible=("Go to",), hidden=("[B",))
        send(b"\x1b[\x1b\r")
        expect("> 待保存")
        expect("\x1b[18;9H", hidden=("Go to", "Enter a message"))
        assert state_file.read_bytes() == original_ledger and not reads.exists()
        send(b"\x10")
        expect("Go to")
        send(b"\x1b[\x1b")
        expect("> 待保存")
        expect("\x1b[18;9H", hidden=("Go to",))
        send(b"\x10\x1b[B\x1b[B\r")
        expect("Inbox  (4/6)")
        send(b"\x10\r")
        expect("> 待保存")
        expect("\x1b[18;9H")
        assert state_file.read_bytes() == original_ledger
        send(b"\x1b[200~" + b"a" * 20000 + b"\x1b[201~")
        expect("Paste exceeds the message limit")
        send(b"\x1b[200~\x10\x1b[31m\x1b[201~")
        expect("Paste contains invalid UTF-8", hidden=("Go to",))
        assert not reads.exists() and not json.loads(state_file.read_text()).get("discussion")
        backup = state / "draft-fixture-backup.json"
        draft_file.rename(backup)
        draft_file.mkdir()
        send("临" + "\x07")
        expect("> 待保存临")
        expect("save discussion draft")
        send(b"\x10\x1b[B\r")
        expect("save discussion draft", visible=("Go to", "› Issues"))
        send(b"\x1b")
        expect("> 待保存临")
        draft_file.rmdir()
        backup.rename(draft_file)
        send(b"\x7f")
        expect("> 待保存")
        send(b"\x07")
        expect("Talk to lead")
        leave()

    controls = {}
    with terminal(frontend, env, 80, repository, controls=controls) as (proc, expect, send, _):
        expect("Talk to lead")
        expect("> 待保存")
        with terminal(frontend, env, 80, repository) as (_, second_expect, _, second_leave):
            second_expect("Talk to lead")
            second_expect("open discussion draft: workspace operation is already running")
            second_leave()
        controls["resize"](80, 24)
        expect("\x1b[22;9H", visible=("Ctrl+P Menu",))
        send(b"\x10\x1b[B\r")
        expect("↑↓ Navigate")
        send(b"\x10")
        expect("Go to")
        send(b"\r")
        expect("> 待保存")
        expect("\x1b[22;9H")
        assert state_file.read_bytes() == original_ledger
        send("后缀")
        draft += "后缀"
        expect("> 待保存后缀")
        saved = await_json(draft_file, lambda value: value["text"] == draft)
        assert saved["cursor"] == len(draft.encode())
        send(b"\x1b[200~incomplete paste")
        proc.kill()
        proc.wait(timeout=8)

    with terminal(frontend, env, 40, repository) as (_, expect, send, leave):
        expect("Talk to lead")
        expect("> 待保存后缀")
        send(b"\r")
        expect("fixture reply")
        records = await_json(state_file, lambda x: len(x.get("discussion", [])) == 2)["discussion"]
        assert records[0]["role"] == "user" and records[0]["text"] == draft
        assert len(reads.read_text().splitlines()) == 1
        assert json.loads(reads.read_text()) == draft
        assert not json.loads(draft_file.read_text())["text"]
        expect("\x1b[18;3H", visible=("Ctrl+J Newline",))
        send("fixture response fails\r")
        expect("Message saved; follow-up failed")
        assert not json.loads(draft_file.read_text())["text"]
        leave()
    state_records = json.loads(state_file.read_text())["discussion"]
    assert [m["text"] for m in state_records if m["role"] == "user"] == [draft, "fixture response fails"]
    assert source.read_text() == "pinned original bytes\n"
    check_plan_action(frontend, env, repository, state_file, draft_file, plan_reads, plan_gate)
    print(json.dumps({"widths": [40, 80], "draft_bytes": len(draft.encode()),
                      "user_messages": 2, "fixed_agent_requests": 2, "terminal_restored": True,
                      "second_editor_rejected": True, "project_entry": project_entry,
                      "input_initially_focused": True, "tab_restored_draft": True, "menu_cancel_ms": menu_cancel_ms,
                      "menu_split_ms": menu_split_ms, "menu_escape_with_queued_keys": True,
                      "resize": [[40, 20], [80, 24], [40, 20]]}))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    parser.add_argument("--project-entry", action="store_true")
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="bean-discussion-composer-") as temp:
        run(args.binary.resolve(), Path(temp), args.project_entry)
