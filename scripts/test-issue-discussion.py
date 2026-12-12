"""Verify isolated task discussions in a real terminal and Git workbench."""

import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile
import time


composer_fixture = runpy.run_path(str(Path(__file__).with_name("test-discussion-composer.py")))
terminal = composer_fixture["terminal"]
await_json = composer_fixture["await_json"]
painted_rows = composer_fixture["painted_rows"]


def browse_issue(expect, send, number):
    expect(f"#{number} Issue message")
    expect("Ctrl+G Browse")
    send(b"\x07")
    expect(f"#{number} Issue discussion")


def check_wide_conversations(frontend, env, repo, state):
    controls = {}
    ledger = state / "workspace.json"
    saved = ledger.read_bytes()
    main = "甲a\u0308\n乙e\u0301"
    first = "第一项"
    second = "任务二 e\u0301"
    sidebar = ("Conversations", " │ ", "#1  First issue", "#2  Second issue")
    # Darwin closes access to a controlling terminal when its session leader
    # exits. Use an ordinary PTY there to keep testing post-exit input.
    with terminal(frontend, env, 112, repo, controls=controls,
                  controlling=sys.platform == "linux") as (_, expect, send, leave):
        expect("\x1b[18;31H", visible=(*sidebar, "› Main conversation", "Talk to lead"))
        controls["resize"](112, 24)
        expect("\x1b[22;31H", visible=sidebar)
        send(b"\x1b[200~" + main.encode() + b"\x1b[201~")
        expect("> 乙e\u0301")
        send(b"\x1b[D")
        expect("\x1b[22;33H", visible=("> 甲a\u0308", "> 乙e\u0301"))

        send(b"\x10\x1b[B\x1b[B\x1b[B")
        expect("› Hide conversations")
        controls["resize"](80, 24)
        expect("› Hide conversations")
        send(b"\r")
        expect("\x1b[22;5H", visible=("> 乙e\u0301",), hidden=sidebar)
        controls["resize"](112, 24)
        expect("\x1b[22;5H", visible=("> 乙e\u0301",), hidden=sidebar)
        send(b"\x10\x1b[B\x1b[B\x1b[B")
        expect("› Show conversations")
        send(b"\r")
        expect("\x1b[22;33H", visible=(*sidebar, "> 乙e\u0301"))

        send(b"\x10\x1b[B\r")
        expect("#2  draft  Second issue", visible=("› ◉ #2  draft  Second issue", "[Issues]"))
        send(b"\r")
        expect("\x1b[22;31H", visible=("› #2  Second issue", "#2 Issue message", "Second discussion only"),
               hidden=("First discussion only", "> 乙e\u0301"))
        send(second)
        expect("> " + second)
        expect("\x1b[22;39H", visible=("> " + second,))
        controls["resize"](40, 20)
        expect("\x1b[18;11H", visible=("> " + second, "#2 Issue message"), hidden=sidebar)
        controls["resize"](112, 24)
        expect("\x1b[22;39H", visible=(*sidebar, "> " + second))

        send(b"\x10\x1b[B\x1b[B\r")
        expect("Review plan  #2")
        expect("q Back", visible=("› Inbox", " │ "))
        send(b"\r")
        expect("a Approve  q Back", visible=("Plan #2 awaiting approval",), hidden=sidebar)
        send(b"q")
        expect("q Back", visible=("› Inbox", "Review plan  #2"))

        send(b"\x10\x1b[B\r")
        expect("#2  draft  Second issue", visible=("› ◉ #2  draft  Second issue", "[Issues]"))
        send(b"\x1b[B\x1b[B\r")
        expect("\x1b[22;31H", visible=("› #1  First issue", "First discussion only"),
               hidden=("Second discussion only", second))
        send(first)
        expect("\x1b[22;37H", visible=("> " + first,))
        send(b"\x10\r")
        expect("\x1b[22;33H", visible=("› Main conversation", "> 乙e\u0301"), hidden=(first, second))
        send("新")
        expect("\x1b[22;35H", visible=("> 乙新e\u0301",))
        leave()

    drafts = {
        "discussion-draft.json": main.replace("乙", "乙新"),
        "issue-1-draft.json": first,
        "issue-2-draft.json": second,
    }
    for name, text in drafts.items():
        path = state / name
        assert json.loads(path.read_text())["text"] == text
        path.unlink()
    assert ledger.read_bytes() == saved
    print(json.dumps({"sidebar": True, "sizes": [[112, 24], [80, 24], [40, 20]],
                      "menu_toggle_preserves_drafts": True, "inbox_review_full_width": True,
                      "two_issue_composers": True, "real_models": False}))


def check_messages(frontend, env, repo, state, second_digest):
    ledger = state / "workspace.json"
    original_bytes = ledger.read_bytes()
    original = json.loads(original_bytes)
    main_file = state / "discussion-draft.json"
    main_draft = "主对话未发送的草稿"
    main_file.write_text(json.dumps({"text": main_draft, "cursor": len(main_draft.encode())}))
    main_file.chmod(0o600)
    main_bytes = main_file.read_bytes()
    issue_files = {number: state / f"issue-{number}-draft.json" for number in (1, 2)}
    first_tail = "记录e\u0301尾部"
    bodies = {
        1: "pmq  第一项追加说明 @lead， @unknown\n```go\n\treturn 安好\n```\n" + first_tail,
        2: "/approve " + second_digest,
    }
    cursors = {1: len(bodies[1].removesuffix("e\u0301尾部").encode()), 2: len(bodies[2]) - 1}
    followups = {number: f"同一任务续写 #{number}" for number in (1, 2)}
    histories = {1: "First discussion only", 2: "Second discussion only"}

    def open_issue(expect, send, number):
        send(b"\t")
        expect("#2  draft")
        if number == 1:
            send(b"\x1b[B\x1b[B")
        send(b"\r")

    def paste(send, text):
        send(b"\x1b[200~" + text.replace("\n", "\r\n").encode() + b"\x1b[201~")

    def replace_ledger(data):
        replacement = ledger.with_suffix(".fixture")
        replacement.write_bytes(data)
        replacement.chmod(0o600)
        replacement.replace(ledger)

    # Run bare bean from the Git checkout with the fixture's private state.
    project_env = {**env, "BEAN_WORKSPACE": str(state)}
    issues_menu = b"\x10\x1b[B\r"
    second_caret = f"\x1b[18;{3 + cursors[2] % 37}H"
    with terminal([frontend[0]], project_env, 40, repo) as (proc, expect, send, _):
        expect("Talk to lead")
        open_issue(expect, send, 2)
        expect("#2 Issue message")
        expect("\x1b[18;3H", visible=(histories[2], "Ctrl+G Browse", "Tab Indent", "\n> \n"),
               hidden=(histories[1], main_draft))
        send(b"\r")
        expect("Enter a message")
        expect("\x1b[18;3H", visible=("#2 Issue message", "\n> \n"))
        assert ledger.read_bytes() == original_bytes
        send(b"\x07")
        expect("#2 Issue discussion")
        expect("i Write")
        send("p")
        expect("#2 Plan")
        expect("q Discussion")
        send("iq")
        expect("#2 Issue discussion")
        expect("i Write")
        send("i")
        expect("#2 Issue message")
        expect("Ctrl+J Newline")
        paste(send, bodies[2])
        expect("> " + bodies[2][:25])
        send(b"\x1b[D")
        await_json(issue_files[2], lambda value: value["text"] == bodies[2] and value["cursor"] == cursors[2])
        draft_before_menu = issue_files[2].read_bytes()
        send(b"\x10")
        expect("Go to")
        expect("Esc Back")
        send(b"\x1b")
        expect("> " + bodies[2][:25])
        expect(second_caret, visible=("Ctrl+P Menu",))
        assert issue_files[2].read_bytes() == draft_before_menu
        with terminal(frontend, env, 40, repo) as (_, other_expect, other_send, other_leave):
            other_expect("Talk to lead")
            open_issue(other_expect, other_send, 2)
            other_expect("#2 Issue discussion")
            other_expect("open discussion draft:", visible=(histories[2],), hidden=("> " + bodies[2][:25],))
            other_expect("i Write")
            other_leave()
        send(b"\x07")
        expect("#2 Issue discussion")
        send("q")
        expect("#2  draft")
        send(b"\x1b[B\x1b[B\r")
        expect("#1 Issue message")
        expect("\x1b[18;3H", visible=(histories[1], "\n> \n"), hidden=(histories[2], bodies[2][:25]))
        # Block the first checkpoint before typing, including any timed save.
        issue_files[1].mkdir()
        try:
            send("pmq")
            expect("> pmq")
            send(issues_menu)
            expect("› Issues")
            expect("save discussion draft", visible=("Go to", "› Issues"))
            send(b"\x1b")
            expect("\x1b[18;6H", visible=("#1 Issue message", "> pmq"))
        finally:
            issue_files[1].rmdir()
        before_indent, after_indent = bodies[1].removeprefix("pmq").split("\t", 1)
        paste(send, before_indent)
        send(b"\t")
        paste(send, after_indent)
        expect("> " + first_tail)
        send(b"\x1b[D" * 3)
        expect("\x1b[18;7H")
        await_json(issue_files[1], lambda value: value["text"] == bodies[1] and value["cursor"] == cursors[1])
        send(issues_menu)
        expect("#1  draft", visible=("› ◉ #1  draft",), hidden=("› ◉ #2  draft",))
        send(b"\x1b[A\x1b[A\r")
        expect(second_caret, visible=("#2 Issue message", "> " + bodies[2][:25]), hidden=(first_tail,))
        send(issues_menu)
        expect("#2  draft", visible=("› ◉ #2  draft",), hidden=("› ◉ #1  draft",))
        send(b"\x1b[B\x1b[B\r")
        expect("\x1b[18;7H", visible=("#1 Issue message", "> " + first_tail), hidden=(bodies[2][:25],))
        assert issue_files[2].read_bytes() == draft_before_menu
        proc.kill()
        proc.wait(timeout=8)
    assert ledger.read_bytes() == original_bytes
    assert main_file.read_bytes() == main_bytes
    assert all(file.stat().st_mode & 0o077 == 0 for file in issue_files.values())
    second_bytes = issue_files[2].read_bytes()

    sizes = ((80, 24, 1, first_tail), (40, 20, 2, bodies[2][:25]))
    failed_receipt = None
    history_key_ms = None
    for columns, height, number, preview in sizes:
        controls = {}
        main_caret = f"\x1b[{height - 2};{3 + 2 * len(main_draft)}H"
        blank_caret = f"\x1b[{height - 2};3H"
        saved_col = 7 if number == 1 else 3 + cursors[2] % (columns - 3)
        draft_caret = f"\x1b[{height - 2};{saved_col}H"
        heading = f"#{number} Issue message"
        with terminal(frontend, env, columns, repo, controls=controls) as (_, expect, send, leave):
            expect("Talk to lead")
            if height != 20:
                controls["resize"](columns, height)
            expect(main_caret, visible=("> " + main_draft,))
            send(b"\x07")
            expect("Talk to lead")
            open_issue(expect, send, number)
            expect(heading)
            expect(draft_caret, visible=(histories[number], "> " + preview), hidden=(histories[3 - number], main_draft))
            if number == 1:
                before_send = ledger.read_bytes()
                long_history = json.loads(before_send)
                notes = long_history["issues"][0]["comments"]
                notes.extend({"ticket": "", "text": "工作记录" * 640} for _ in range(128))
                notes.append({"ticket": "fixture", "text": "最新任务历史"})
                long_bytes = json.dumps(long_history, ensure_ascii=False).encode()
                replace_ledger(long_bytes)
                try:
                    expect("最新任务历史")
                    keyed_at = time.monotonic()
                    send("X")
                    expect("> 记录Xe\u0301尾部")
                    history_key_ms = round(1000 * (time.monotonic() - keyed_at), 1)
                    send(b"\x7f")
                    expect(draft_caret, visible=("最新任务历史", "> " + preview))
                    assert ledger.read_bytes() == long_bytes
                finally:
                    replace_ledger(before_send)
                moved = json.loads(before_send)
                moved["issues"].pop(0)
                moved_bytes = json.dumps(moved).encode()
                replace_ledger(moved_bytes)
                try:
                    expect("Issue is unavailable", visible=(heading,), hidden=(histories[2],))
                    send(b"\r")
                    expect("issue not found", visible=(heading, "> " + preview), hidden=(histories[2],))
                    expect(draft_caret)
                    pending = await_json(issue_files[number], lambda value: value.get("message_id"))
                    assert pending["text"] == bodies[number] and pending["cursor"] == cursors[number]
                    assert ledger.read_bytes() == moved_bytes
                    failed_receipt = pending["message_id"]
                    send(b"\x1b[C\x1b[D")
                    expect(draft_caret, hidden=("issue not found",))
                    send(b"\x13")
                    expect("issue not found", visible=(heading, "> " + preview), hidden=(histories[2],))
                    assert json.loads(issue_files[number].read_text()) == pending
                    assert ledger.read_bytes() == moved_bytes
                finally:
                    replace_ledger(before_send)
                expect(histories[1])
                invalid = b"invalid fixture ledger\n"
                replace_ledger(invalid)
                try:
                    send(b"\r")
                    expect("read workspace record")
                    expect(draft_caret, visible=(heading, histories[number], "> " + preview))
                    pending = await_json(issue_files[number], lambda value: value.get("message_id"))
                    assert pending["text"] == bodies[number] and pending["cursor"] == cursors[number]
                    assert ledger.read_bytes() == invalid
                    assert pending["message_id"] == failed_receipt
                finally:
                    replace_ledger(before_send)
            send(b"\r")
            expect(f"Message saved to issue #{number}")
            expect(blank_caret, visible=(heading, preview, "\n> \n"), hidden=("> " + preview,))
            assert json.loads(ledger.read_text())["issues"][number - 1]["comments"][-1]["text"] == bodies[number]
            assert json.loads(issue_files[number].read_text())["text"] == ""
            if number == 1:
                assert issue_files[2].read_bytes() == second_bytes
            send(followups[number])
            expect("> " + followups[number])
            send(b"\r")
            expect(f"Message saved to issue #{number}")
            expect(blank_caret, visible=(heading, followups[number], "\n> \n"), hidden=("> " + followups[number],))
            send(b"\x07")
            expect(f"#{number} Issue discussion")
            expect("i Write")
            send("m")
            expect(main_caret, visible=("Talk to lead", "> " + main_draft))
            leave()
        assert main_file.read_bytes() == main_bytes

    updated = json.loads(ledger.read_text())
    receipts = updated.pop("discussion_commands")
    assert len(receipts) == len(set(receipts)) == 4 and failed_receipt in receipts
    for issue in updated["issues"]:
        number = issue["number"]
        followup = issue["comments"].pop()
        assert followup["text"] == followups[number] and followup["ticket"] == ""
        added = issue["comments"].pop()
        assert added["text"] == bodies[number] and added["ticket"] == ""
        assert added.get("mentions", []) == (["lead"] if number == 1 else [])
    assert updated == original
    print(json.dumps({"issue_message_columns": [80, 40], "issue_messages": [1, 2],
                      "terminal_sizes": [[columns, height] for columns, height, _, _ in sizes],
                      "focused_on_entry": True, "focused_after_send": True, "per_issue_cursors_restored": True,
                      "issues_menu_return": [1, 2, 1], "failed_switch_kept_draft": True,
                      "locked_issue_history_visible": True, "failed_send_kept_draft": True,
                      "missing_issue_refused": True, "long_history_key_ms": history_key_ms,
                      "drafts_isolated": True, "command_literal": True, "main_draft_preserved": True,
                      "recorded_receipts": len(receipts), "terminal_restored": True}))


def check_reflow(frontend, env, repo, ledger, digests):
    original = ledger.read_bytes()
    transcript, controls = bytearray(), {}
    down = b"\x1b[B"
    # A 40-column terminal reserves column 40. The two tab cells fall on
    # either side of that wrap, and the combined letter occupies cell 79.
    wide_comments = {1: "甲" * 19 + "  " + "乙" * 19 + "e\u0301",
                     2: "丁" * 19 + "  " + "戊" * 19 + "a\u0308"}
    narrow_comments = {1: "e\u0301" + "丙" * 19, 2: " " + "戊" * 19}
    narrow_plans = {1: digests[1][32:], 2: '  "number": 2,'}
    wide_plans = {1: "SHA256 " + digests[1], 2: narrow_plans[2]}

    with terminal(frontend, env, 40, repo, transcript=transcript, controls=controls) as (_, expect, send, leave):
        expect("Talk to lead")

        def open_issue(number):
            send(b"\t")
            expect("#2  draft")
            if number == 1:
                send(down * 2)
            send(b"\r")
            browse_issue(expect, send, number)
            expect("i Write")

        def top(row, view):
            actual = painted_rows(transcript).get(4, b"").decode()
            assert actual == row, f"{view} top row was {actual!r}, expected {row!r}"

        for number, history_scroll, plan_scroll in ((1, 6, 1), (2, 7, 4)):
            open_issue(number)
            send(down * history_scroll)
            expect("\x1b[4;1H" + narrow_comments[number])
            send("p")
            expect(f"#{number} Plan")
            send(down * plan_scroll)
            expect("\x1b[4;1H" + narrow_plans[number])
            send("m")
            expect("Talk to lead")

        controls["resize"](80, 24)
        expect("\x1b[22;3H")
        for number in (1, 2):
            open_issue(number)
            top(wide_comments[number], f"issue {number} discussion after 40 to 80 columns")
            send("p")
            expect(f"#{number} Plan")
            expect("q Discussion")
            top(wide_plans[number], f"issue {number} plan after 40 to 80 columns")
            if number == 1:
                send("m")
                expect("Talk to lead")

        controls["resize"](40, 20)
        expect("\x1b[H\x1b[2J")
        expect("q Discussion")
        top(narrow_plans[2], "issue 2 plan after 80 to 40 columns")
        send("q")
        expect("#2 Issue discussion")
        expect("i Write")
        top(narrow_comments[2], "issue 2 discussion after 80 to 40 columns")
        send("m")
        expect("Talk to lead")

        open_issue(1)
        top(narrow_comments[1], "issue 1 discussion reopened at 40 columns")
        send("p")
        expect("#1 Plan")
        expect("q Discussion")
        top(narrow_plans[1], "issue 1 plan reopened at 40 columns")
        leave()
    assert ledger.read_bytes() == original
    print(json.dumps({"reflow_sizes": [[40, 20], [80, 24], [40, 20]], "issues": [1, 2],
                      "combined_grapheme_cell_at_80_columns": 79, "tab_cells_across_40_column_wrap": [1, 1],
                      "discussion_and_plan_anchors_restored": True, "ledger_unchanged": True}))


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
    check_wide_conversations([*argv, "desk"], env, repo, home)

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
            browse_issue(expect, send, 2)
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
            browse_issue(expect, send, 1)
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
            browse_issue(expect, send, 2)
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
            browse_issue(expect, send, 1)
            expect("i Write", visible=("#1 Issue discussion\nFirst discussion only",))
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
    bean("comment", "1", "-", "甲" * 19 + "\t" + "乙" * 19 + "e\u0301" + "丙" * 45)
    bean("comment", "2", "-", "第二条定位段落\n" + "丁" * 19 + "\t" + "戊" * 19 + "a\u0308" + "己" * 45)
    check_reflow([*argv, "desk"], env, repo, home / "workspace.json", {1: first["digest"], 2: second["digest"]})
    check_messages([*argv, "desk"], env, repo, home, second["digest"])
    assert agent_calls.read_text().splitlines() == ["planning", "planning"]

    # A second CLI adds a new issue while the user waits on the selected row.
    with terminal([binary], {**env, "BEAN_WORKSPACE": str(home)}, 80, repo) as (_, expect, send, leave):
        expect("Talk to lead")
        send(b"\t")
        expect("#1  draft  First issue")
        send(b"\x1b[B\x1b[B")
        expect("#1  draft  First issue", visible=("› ◉ #1  draft",))
        bean("plan", "Third issue")
        after_plan = (home / "workspace.json").read_bytes()
        expect("#3  draft  Third issue")
        expect("#1  draft  First issue")
        expect("fixture  lead", visible=("› ◉ #1  draft",), hidden=("› ◉ #2  draft",))
        send(b"\r")
        expect("\x1b[18;3H", visible=("#1 Issue message", "同一任务续写 #1"))
        send(b"\x07q")
        expect("#1  draft  First issue", visible=("› ◉ #1  draft",))
        send(b"\x1b[B\r")
        expect("fixture task")
        leave()
    assert (home / "workspace.json").read_bytes() == after_plan
    assert agent_calls.read_text().splitlines() == ["planning"] * 3
    assert src.read_text() == "original tracked file\n"
    assert subprocess.check_output(["git", "-C", repo, "status", "--porcelain"], env=env) == b""


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="bean-issue-discussion-") as tmp:
        run(Path(sys.argv[1]).resolve(), Path(tmp))
