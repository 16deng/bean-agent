"""Fixed stdio peers for an end-to-end, model-free knowledge-pair run."""

import hashlib
import json
from pathlib import Path
import sys


fixture_dir = Path(__file__).parent


class Peer:
    def __init__(self):
        self.thread = "pair-start"
        self.turn = 0

    def send(self, packet):
        print(json.dumps(packet), flush=True)

    def receive(self):
        return json.loads(sys.stdin.readline())

    def reply(self, packet, result):
        self.send({"id": packet["id"], "result": result})

    def request(self, method):
        packet = self.receive()
        assert packet["method"] == method, packet["method"]
        return packet

    def start_turn(self):
        packet = self.request("turn/start")
        self.turn += 1
        self.reply(packet, {"turn": {"id": str(self.turn)}})
        return packet["params"]["input"][0]["text"]

    def finish_turn(self, answer="ok"):
        params = {"threadId": self.thread, "turnId": str(self.turn)}
        self.send({"method": "item/completed", "params": {
            **params, "item": {"type": "agentMessage", "text": answer},
        }})
        self.send({"method": "turn/completed", "params": {
            **params, "turn": {"id": str(self.turn), "status": "completed"},
        }})

    def tool(self, name, arguments=None, error=None):
        self.send({"id": name, "method": "item/tool/call", "params": {
            "threadId": self.thread, "turnId": str(self.turn), "tool": name,
            "arguments": arguments or {},
        }})
        packet = self.receive()
        assert packet["id"] == name
        response = packet["result"]
        body = json.loads(response["contentItems"][0]["text"])
        assert response["success"] == (error is None), (name, body)
        if error is not None:
            assert body == {"error": error}, (name, body)
        return body


def main_turns(peer, expected):
    peer.start_turn()
    plan = peer.tool("bean_plan")
    assert plan["active"] and plan["approved_by"] == "owner"
    assert plan["knowledge_manifest"] == expected["manifest"]
    assert "knowledge_text" not in plan
    assert peer.tool("bean_delegate")["run_id"] == 1
    peer.finish_turn("delegated")
    peer.start_turn()
    peer.finish_turn("42")
    peer.start_turn()
    delivered = peer.tool("bean_open_delivery")
    assert delivered["receipt"]["run_id"] == 1
    accepted = peer.tool("bean_accept", {"open_ref": delivered["open_ref"]})
    assert accepted["accepted_sha256"] == delivered["sha256"]
    peer.finish_turn("accepted fixture delivery")


def worker_turn(peer, expected):
    task = peer.start_turn()
    (fixture_dir / "worker-task.txt").write_text(task, encoding="utf-8")
    entries = expected["manifest"]["entries"]
    assert all(f'{e["alias"]}，第 {e["version"]} 版，SHA-256 {e["sha256"]}' in task for e in entries)
    peer.tool("bean_read_knowledge", {"alias": "unselected", "level": "summary"}, "not_found")
    peer.tool("bean_read_knowledge", {"alias": entries[0]["alias"], "level": "full"}, "knowledge_budget_exceeded")
    used = 0
    for entry in entries:
        note = peer.tool("bean_read_knowledge", {"alias": entry["alias"], "level": "summary"})
        body = note["text"].encode()
        assert note["knowledge_sha256"] == entry["sha256"] and note["level"] == "summary"
        assert note["run_id"] == 1 and note["attempt_id"]
        assert hashlib.sha256(body).hexdigest() == note["layer_sha256"] == entry["summary_sha256"]
        assert note["bytes"] == len(body)
        used += len(body)
    assert used == expected["manifest"]["budget_bytes"]
    for entry in entries:
        peer.tool("bean_read_knowledge", {"alias": entry["alias"], "level": "title"}, "knowledge_budget_exceeded")
    peer.tool("bean_read_file", {"path": "ledger/range.go"})
    peer.tool("bean_read_file", {"path": "ledger/range_test.go"})
    assert peer.tool("bean_go_test")["exit"] == 1
    peer.tool("bean_edit_source", {"old": "day > start && day <= next", "new": "day >= start && day < next"})
    assert peer.tool("bean_go_test")["exit"] == 0
    peer.tool("bean_submit")
    peer.finish_turn()


if sys.argv[1:] == ["--version"]:
    print("fixed-knowledge-pair 1")
elif sys.argv[1] == "sandbox":
    # Fixed replies for the CLI probes. Native sandboxing has its own tests.
    if sys.argv[7] == "/bin/cat":
        selected = Path(sys.argv[8])
        assert selected in (Path.cwd() / "ledger/range.go", Path.cwd() / "public.txt")
        sys.stdout.buffer.write(selected.read_bytes())
    else:
        assert sys.argv[7:9] == ["/bin/sh", "-c"]
        print("DENIED")
elif sys.argv[1] == "app-server":
    peer = Peer()
    try:
        expected = json.loads((fixture_dir / "expectation.json").read_text())
        peer.reply(peer.request("initialize"), {})
        peer.request("initialized")
        thread_req = peer.request("thread/start")
        tools = {tool["name"] for tool in thread_req["params"]["dynamicTools"]}
        worker = "bean_read_file" in tools
        peer.thread = "pair-worker" if worker else "pair-main"
        peer.reply(thread_req, {"thread": {"id": peer.thread}, "model": "fixed-program"})
        (worker_turn if worker else main_turns)(peer, expected)
    except Exception as error:
        (fixture_dir / (peer.thread + "-error.txt")).write_text(repr(error))
        raise
else:
    raise RuntimeError("unexpected fixed runner invocation")
