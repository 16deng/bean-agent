"""Verify isolated task discussions in a real terminal and Git workbench."""

import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile


composer_fixture = runpy.run_path(str(Path(__file__).with_name("test-discussion-composer.py")))
terminal = composer_fixture["terminal"]
await_json = composer_fixture["await_json"]


def check_messages(frontend, env, repo, state, second_digest):
    ledger = state / "workspace.json"
    original = json.loads(ledger.read_text())
    main_file = state / "discussion-draft.json"
    main_draft = "主对话未发送的草稿"
    main_file.write_text(json.dumps({"text": main_draft, "cursor": len(main_draft.encode())}))
    main_file.chmod(0o600)
    main_bytes = main_file.read_bytes()
    issue_files = {number: state / f"issue-{number}-draft.json" for number in (1, 2)}
    bodies = {
        1: "  第一项追加说明 @lead， @unknown\n```go\n\treturn 安好\n```\n记录尾部",
        2: "/approve " + second_digest,
    }

    def open_issue(expect, send, number):
        send(b"\t")
        expect("#2  draft")
        if number == 1:
            send(b"\x1b[B\x1b[B")
        send(b"\r")
        expect(f"#{number} Issue discussion")
        expect("i Write")

    def open_composer(expect, send, number):
        send("i")
        expect(f"#{number} Issue message")
        expect("Ctrl+J Newline")

    def paste(send, text):
        send(b"\x1b[200~" + text.replace("\n", "\r\n").encode() + b"\x1b[201~")

    with terminal(frontend, env, 40, repo) as (proc, expect, send, _):
        expect("Talk to lead")
        open_issue(expect, send, 2)
        send("p")
        expect("#2 Plan")
        expect("q Discussion")
        send("iq")
        expect("#2 Issue discussion")
        expect("i Write")
        open_composer(expect, send, 2)
        paste(send, bodies[2])
        expect("> " + bodies[2][:25])
        await_json(issue_files[2], lambda value: value["text"] == bodies[2])
        draft_before_menu = issue_files[2].read_bytes()
        send(b"\x10")
        expect("Go to")
        expect("Esc Back")
        send(b"\x1b")
        expect("> " + bodies[2][:25])
        assert issue_files[2].read_bytes() == draft_before_menu
        send(b"\x07")
        expect("#2 Issue discussion")
        send("q")
        expect("#2  draft")
        send(b"\x1b[B\x1b[B\r")
        expect("#1 Issue discussion")
        expect("i Write")
        open_composer(expect, send, 1)
        before_indent, after_indent = bodies[1].split("\t", 1)
        paste(send, before_indent)
        send(b"\t")
        paste(send, after_indent)
        expect("> 记录尾部")
        await_json(issue_files[1], lambda value: value["text"] == bodies[1])
        proc.kill()
        proc.wait(timeout=8)
    assert json.loads(ledger.read_text()) == original
    assert main_file.read_bytes() == main_bytes
    assert all(file.stat().st_mode & 0o077 == 0 for file in issue_files.values())
    second_bytes = issue_files[2].read_bytes()

    for columns, number, preview in ((80, 1, "记录尾部"), (40, 2, bodies[2][:25])):
        with terminal(frontend, env, columns, repo) as (_, expect, send, leave):
            expect("Talk to lead")
            expect("> " + main_draft)
            send(b"\x07")
            expect("Talk to lead")
            open_issue(expect, send, number)
            open_composer(expect, send, number)
            expect("> " + preview)
            send(b"\r")
            expect(f"#{number} Issue discussion")
            expect(f"Message saved to issue #{number}")
            assert json.loads(ledger.read_text())["issues"][number - 1]["comments"][-1]["text"] == bodies[number]
            assert json.loads(issue_files[number].read_text())["text"] == ""
            if number == 1:
                assert issue_files[2].read_bytes() == second_bytes
            send("m")
            expect("Talk to lead")
            expect("> " + main_draft)
            leave()
        assert main_file.read_bytes() == main_bytes

    updated = json.loads(ledger.read_text())
    receipts = updated.pop("discussion_commands")
    assert len(receipts) == len(set(receipts)) == 2
    for issue in updated["issues"]:
        number = issue["number"]
        added = issue["comments"].pop()
        assert added["text"] == bodies[number] and added["ticket"] == ""
        assert added.get("mentions", []) == (["lead"] if number == 1 else [])
    assert updated == original
    print(json.dumps({"issue_message_columns": [80, 40], "issue_messages": [1, 2],
                      "drafts_isolated": True, "command_literal": True, "main_draft_preserved": True,
                      "recorded_receipts": len(receipts), "terminal_restored": True}))


def run(binary, root):
    env = {**os.environ, "HOME": str(root / "home"), "TERM": "xterm"}
    env.pop("OPENAI_API_KEY", None)
    env.pop("BEAN_WORKSPACE", None)
    Path(env["HOME"]).mkdir()
    repo = root / "repository-name-longer-than-the-forty-column-terminal"
    subprocess.run(["git", "init", "-q", repo], env=env, check=True)
    src = repo / "README.md"
    src.write_text("original tracked file\n")
    subprocess.run(["git", "-C", repo, "add", "."], env=env, check=True)
    subprocess.run(["git", "-C", repo, "-c", "user.name=Fixture", "-c",
                    "user.email=fixture@example.test", "commit", "-qm", "fixture"],
                   env=env, check=True)
    fixed_agent = root / "fixed-plan.py"
    fixed_agent.write_text(
        "import json, sys\n"
        "from pathlib import Path\n"
        "request = json.load(sys.stdin)\n"
        "with Path(sys.argv[1]).open('a') as log:\n"
        "    log.write(request['role'] + '\\n')\n"
        "assert request['role'] == 'planning'\n"
        "proposal = {'goal':request['discussion'][-1]['text'],'tickets':["
        "{'id':'fixture','title':'fixture task','brief':'scope','agent':'lead',"
        "'write':['README.md'],'checks':['unit']}]}\n"
        "print(json.dumps({'session':'fixed-plan', 'text':json.dumps(proposal)}))\n"
    )
    agent_calls = root / "agent-calls.txt"
    config = root / "config.json"
    config.write_text(json.dumps({
        "main": "lead", "reviewer": "lead", "context": ["README.md"],
        "checks": {"unit": {"argv": ["true"]}},
        "agents": {"lead": {"kind": "command", "command": sys.executable,
                            "args": [str(fixed_agent), str(agent_calls)]}},
    }))
    home = root / "private-state"
    argv = [binary, "workspace", "--state", home]

    def bean(*args):
        result = subprocess.run([*argv, *args], env=env, cwd=repo, capture_output=True, timeout=10)
        assert result.returncode == 0, result.stderr
        return result.stdout

    bean("init", repo, config)
    first = json.loads(bean("plan", "First issue"))
    second = json.loads(bean("plan", "Second issue"))
    assert [first["number"], second["number"]] == [1, 2]
    bean("comment", "1", "-", "First discussion only")
    bean("comment", "2", "fixture", "Second discussion only")
    state_bytes = (home / "workspace.json").read_bytes()

    sizes = ((40, 20), (80, 24))
    for columns, height in sizes:
        controls = {}
        main_cursor = f"\x1b[{height - 2};3H"
        main_input = ("Talk to lead", "\n> \n", "Ctrl+J Newline")
        # The SHA256 header occupies an extra row at 40 columns.
        plan_number_row = 8 if columns == 40 else 7
        with terminal([*argv, "desk"], env, columns, repo, controls=controls) as (_, expect, send, leave):
            expect("Talk to lead")
            if height != 20:
                controls["resize"](columns, height)
            expect(main_cursor, visible=main_input)
            send(b"\t")
            expect("#2  draft")
            send(b"\r")
            expect("#2 Issue discussion")
            expect("Second issue")
            expect("Second discussion only", absent=("First discussion only",))
            expect("p Plan", absent=("First discussion only",))
            send(b"\x1b[B")
            expect("Second discussion only", visible=("#2 Issue discussion",),
                   hidden=("First discussion only", "Second issue"))
            expect("p Plan")
            send("p")
            expect("#2 Plan")
            expect("SHA256 " + second["digest"][:16], absent=(first["digest"][:16],))
            expect("q Discussion")
            send(b"\x1b[B")
            expect('"number": 2', visible=("#2 Plan", "q Discussion"),
                   hidden=("SHA256 ", first["digest"][:16]))
            send("q")
            expect("#2 Issue discussion")
            expect("Second discussion only", absent=("Second issue",))
            send("q")
            expect("#2  draft")
            send(b"\x1b[B\x1b[B\r")
            expect("#1 Issue discussion")
            expect("\x1b[4;1HFirst issue")
            expect("First discussion only", absent=("Second discussion only",))
            expect("p Plan", absent=("Second discussion only",))
            send(b"\x1b[B" * 2)
            expect("\x1b[4;1HFirst discussion only")
            send("p")
            expect("#1 Plan")
            expect("SHA256 " + first["digest"][:16], absent=(second["digest"][:16],))
            send(b"\x1b[B" * 2)
            expect(f'\x1b[{plan_number_row - 2};1H  "number": 1', hidden=("SHA256 ",))

            send(b"\t\t")
            expect("\x1b[3;1HInbox")
            send(b"\t" * 3)
            expect(main_cursor, visible=main_input)
            send(b"\t")
            expect("#2  draft")
            send(b"\r")
            expect("#2 Issue discussion")
            reopened = expect("Second discussion only", hidden=("Second issue", "First discussion only"))
            assert reopened.endswith(b"\x1b[6;1HSecond discussion only"), reopened
            send("p")
            expect("#2 Plan")
            expect(f'\x1b[{plan_number_row - 1};1H  "number": 2', hidden=("SHA256 ",))
            send("m")
            expect(main_cursor, visible=main_input)

            send(b"\t")
            expect("#2  draft")
            send(b"\x1b[B\x1b[B\r")
            expect("#1 Issue discussion")
            expect("\x1b[4;1HFirst discussion only")
            send("p")
            expect("#1 Plan")
            expect(f'\x1b[{plan_number_row - 2};1H  "number": 1', hidden=("SHA256 ",))
            send("q")
            expect("#1 Issue discussion")
            expect("\x1b[4;1HFirst discussion only")
            leave()
        assert (home / "workspace.json").read_bytes() == state_bytes
    print(json.dumps({"terminal_columns": [40, 80], "issues": [2, 1], "plan_digests_match": True,
                      "terminal_sizes": sizes, "issue_number_pinned_after_scroll": True,
                      "per_issue_discussion_and_plan_offsets_restored": True, "main_input_restored": True,
                      "read_only": True, "real_models": False}))
    check_messages([*argv, "desk"], env, repo, home, second["digest"])
    assert agent_calls.read_text().splitlines() == ["planning", "planning"]
    assert src.read_text() == "original tracked file\n"
    assert subprocess.check_output(["git", "-C", repo, "status", "--porcelain"], env=env) == b""


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="bean-issue-discussion-") as tmp:
        run(Path(sys.argv[1]).resolve(), Path(tmp))
