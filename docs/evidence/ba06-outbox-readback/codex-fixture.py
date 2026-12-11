#!/usr/bin/env python3
"""Fixed app-server protocol fixture. It uses only synthetic test files."""

import json
import sys
from pathlib import Path


def send(payload):
    print(json.dumps(payload), flush=True)


def receive():
    text = sys.stdin.readline()
    if not text:
        raise SystemExit(0)
    return json.loads(text)


def reply(request, result):
    send({"id": request["id"], "result": result})


def notify(method, params):
    send({"method": method, "params": params})


def tool(thread, turn, name, arguments=None):
    send({
        "id": 1001,
        "method": "item/tool/call",
        "params": {
            "threadId": thread,
            "turnId": turn,
            "tool": name,
            "arguments": arguments or {},
        },
    })
    response = receive()["result"]
    body = json.loads(response["contentItems"][0]["text"])
    return response["success"], body


def passed(thread, turn, name, arguments=None):
    ok, body = tool(thread, turn, name, arguments)
    assert ok, name
    return body


def app_server():
    modes = Path(sys.argv[0]).resolve().parent
    mode = (modes / "mode").read_text().strip()
    number = 0
    while True:
        request = receive()
        match request["method"]:
            case "initialize":
                reply(request, {})
            case "initialized":
                continue
            case "thread/start":
                tools = {item["name"] for item in request["params"]["dynamicTools"]}
                role = "worker" if "bean_go_test" in tools else "main"
                with (modes / "sessions").open("a") as log:
                    log.write(role + "\n")
                thread = "pr22-fixture-" + role
                reply(request, {"thread": {"id": thread}, "model": "fixed-protocol-fixture"})
            case "turn/start":
                number += 1
                turn = "turn-" + str(number)
                reply(request, {"turn": {"id": turn}})
                if role == "worker":
                    if mode == "foreground-eof-loss-503":
                        receive()
                        raise AssertionError("fixture unexpectedly received input while blocked")
                    if "bean_read_knowledge" in tools:
                        note = passed(thread, turn, "bean_read_knowledge", {"level": "summary"})
                        summary = "包含当月首日，排除下月首日。\n"
                        assert note["level"] == "summary"
                        assert note["text"] == summary
                        assert note["bytes"] == len(summary.encode())
                    for path in ("ledger/range.go", "ledger/range_test.go"):
                        passed(thread, turn, "bean_read_file", {"path": path})
                    red = passed(thread, turn, "bean_go_test")
                    assert red["exit"] == 1
                    if mode == "native-disconnect":
                        raise SystemExit(9)
                    passed(thread, turn, "bean_edit_source", {
                        "old": "day > start && day <= next",
                        "new": "day >= start && day < next",
                    })
                    green = passed(thread, turn, "bean_go_test")
                    assert green["exit"] == 0
                    ok, submission = tool(thread, turn, "bean_submit")
                    if mode in ("durable-read-eio", "partial-save-eio"):
                        assert not ok and "input/output error" in submission["error"]
                        (modes / "fault-observed").write_text(submission["error"])
                    elif mode == "saved-result-both-acks-lost":
                        assert not ok and "bean retry-result" in submission["error"]
                    else:
                        assert ok and submission["receipt"]["status"] == "already_applied"
                elif number == 1:
                    passed(thread, turn, "bean_delegate")
                elif number == 3:
                    delivered = passed(thread, turn, "bean_open_delivery")
                    passed(thread, turn, "bean_accept", {"open_ref": delivered["open_ref"]})
                notify("item/completed", {
                    "threadId": thread,
                    "turnId": turn,
                    "item": {"type": "agentMessage", "text": "42" if number == 2 else "fixture"},
                })
                notify("turn/completed", {
                    "threadId": thread,
                    "turn": {"id": turn, "status": "completed"},
                })
            case other:
                raise AssertionError(other)


match sys.argv[1]:
    case "--version":
        print("codex-pr22-fixed-protocol-fixture")
    case "sandbox":
        if "/bin/cat" in sys.argv:
            sys.stdout.buffer.write(Path(sys.argv[-1]).read_bytes())
        elif "/bin/sh" in sys.argv:
            # The application is exercising the handshake with a mock adapter.
            # The actual Codex sandbox receives separate coverage.
            print("DENIED")
        else:
            raise AssertionError("unexpected probe")
    case "app-server":
        app_server()
    case other:
        raise AssertionError(other)
