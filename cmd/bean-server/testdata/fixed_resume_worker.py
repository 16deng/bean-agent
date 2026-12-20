"""Fixed Codex protocol peer for the project-note replacement regression."""

import hashlib
import json
from pathlib import Path
import sys


def send(packet):
    print(json.dumps(packet), flush=True)


def receive():
    return json.loads(sys.stdin.readline())


def request(method, result):
    packet = receive()
    assert packet["method"] == method, packet["method"]
    send({"id": packet["id"], "result": result})
    return packet["params"]


def call(tool, arguments=None, error=None):
    send({"id": tool, "method": "item/tool/call", "params": {
        "threadId": "fixed-resume", "turnId": "replace", "tool": tool,
        "arguments": arguments or {},
    }})
    reply = receive()
    assert reply["id"] == tool
    result = reply["result"]
    body = json.loads(result["contentItems"][0]["text"])
    assert result["success"] == (error is None), (tool, body)
    if error is not None:
        assert body == {"error": error}, (tool, body)
    return body


def run_worker():
    expected = json.loads(Path(__file__).with_name("expectation.json").read_text())
    source = expected["source"]
    request("initialize", {})
    assert receive()["method"] == "initialized"
    thread = request("thread/start", {"thread": {"id": "fixed-resume"}, "model": "fixed-program"})
    assert "bean_read_knowledge" in [tool["name"] for tool in thread["dynamicTools"]]
    task = request("turn/start", {"turn": {"id": "replace"}})["input"][0]["text"]
    assert f'{source["alias"]}，第 {source["version"]} 版，SHA-256 {source["sha256"]}' in task
    Path(__file__).with_name("worker-context.txt").write_text(thread["baseInstructions"] + "\n" + task, encoding="utf-8")

    call("bean_read_knowledge", {"level": "summary", "sha256": hashlib.sha256(b"another selector").hexdigest()}, "invalid_request")
    call("bean_read_knowledge", {"level": "full"}, "knowledge_budget_exceeded")
    note = call("bean_read_knowledge", {"level": "summary"})
    text = note.pop("text").encode()
    assert note == {"run_id": expected["run"], "attempt_id": expected["attempt"],
                    "knowledge_sha256": source["sha256"], "level": "summary",
                    "bytes": expected["summary_bytes"], "layer_sha256": expected["summary_digest"]}
    assert len(text) == note["bytes"] and hashlib.sha256(text).hexdigest() == note["layer_sha256"]
    call("bean_read_knowledge", {"level": "title"}, "knowledge_budget_exceeded")
    call("bean_read_file", {"path": "private/unselected.md"}, "scope_denied")

    call("bean_read_file", {"path": "ledger/range.go"})
    call("bean_read_file", {"path": "ledger/range_test.go"})
    assert call("bean_go_test")["exit"] == 1
    call("bean_edit_source", {"old": "day > start && day <= next", "new": "day >= start && day < next"})
    assert call("bean_go_test")["exit"] == 0
    receipt = call("bean_submit")
    assert call("bean_submit") == receipt
    send({"method": "turn/completed", "params": {"threadId": "fixed-resume",
          "turn": {"id": "replace", "status": "completed"}}})


if sys.argv[1:] == ["--version"]:
    print("fixed-resume-worker 1")
elif sys.argv[1] == "sandbox":
    # The CLI probes are simulated. This fixture does not test native sandboxing.
    if sys.argv[7:] == ["/bin/cat", str(Path.cwd() / "ledger/range.go")]:
        sys.stdout.buffer.write(Path("ledger/range.go").read_bytes())
    else:
        assert sys.argv[7:9] == ["/bin/sh", "-c"]
        print("DENIED")
elif sys.argv[1] == "app-server":
    # Failures are saved separately because the native adapter discards stderr.
    try:
        run_worker()
    except Exception as error:
        Path(__file__).with_name("worker-error.txt").write_text(repr(error))
        raise
else:
    raise RuntimeError("unexpected fixed worker invocation")
