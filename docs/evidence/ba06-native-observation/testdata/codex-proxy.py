#!/usr/bin/env python3
"""Forward a real Codex stdio session; interrupt only the owned worker child."""
import ctypes
import datetime
import hashlib
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import threading

config = json.loads(Path(__file__).with_name("native-cut.json").read_text(encoding="utf-8"))
real = config["real"]


def restore_native_probe_paths():
    # The real CLI must be able to re-exec itself inside its own bwrap probe.
    # Replace the two proxy installation paths with the unwrapped CLI's exact
    # paths in this session's newly generated permission file. Keep every
    # other allow, deny and network setting byte-for-byte.
    state = Path(os.environ["CODEX_HOME"])
    home = Path(os.environ["HOME"])
    scratch = state.parent
    if state.name != "state" or home != scratch / "home" or not scratch.name.startswith("codex-"):
        raise RuntimeError("not a launcher-created scratch configuration")
    policy = state / "config.toml"
    if policy.is_symlink() or not policy.is_file():
        raise RuntimeError("expected a regular scratch permission file")
    old_proxy = Path(__file__).resolve()
    native = Path(real)
    old_helper = old_proxy.parent.parent / "codex-resources" / "bwrap"
    native_helper = native.parent.parent / "codex-resources" / "bwrap"
    original = policy.read_text(encoding="utf-8")
    if original.count('="deny"\n') != 2 or '[permissions.bean.network]\nenabled=false\n' not in original:
        raise RuntimeError("unexpected scratch isolation policy")
    updated = original
    for proxy_path, actual_path in ((old_proxy, native), (old_helper, native_helper)):
        before = f'{json.dumps(str(proxy_path))}="read"\n'
        after = f'{json.dumps(str(actual_path))}="read"\n'
        if before in updated:
            updated = updated.replace(before, after, 1)
    if updated != original:
        policy.write_text(updated, encoding="utf-8")


if sys.argv[1:2] != ["app-server"]:
    if sys.argv[1:2] == ["sandbox"]:
        restore_native_probe_paths()
    os.execv(real, [real, *sys.argv[1:]])


parent = os.getpid()


def terminate_with_parent():
    libc = ctypes.CDLL(None, use_errno=True)
    if libc.prctl(1, signal.SIGTERM, 0, 0, 0) != 0 or os.getppid() != parent:
        os._exit(125)


child = subprocess.Popen(
    [real, *sys.argv[1:]],
    stdin=subprocess.PIPE,
    stdout=subprocess.PIPE,
    stderr=subprocess.DEVNULL,
    preexec_fn=terminate_with_parent,
)
receipt = Path(config["output"]) / f"app-server-{parent}.jsonl"
guard = threading.RLock()
role = "unclassified"
thread_request = None
thread = ""
calls = {}
red_sent = False
edit_applied = False
cut = False
approved_files = {"ledger/range.go", "ledger/range_test.go"}
known_tools = {
    "bean_plan", "bean_delegate", "bean_open_delivery", "bean_accept",
    "bean_read_file", "bean_go_test", "bean_edit_source", "bean_submit", "bean_read_knowledge",
}


def event(kind, **fields):
    row = {
        "at": datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="microseconds"),
        "kind": kind,
        "role": role,
        "wrapper_pid": parent,
        "child_pid": child.pid,
        **fields,
    }
    with receipt.open("a", encoding="utf-8") as log:
        log.write(json.dumps(row, ensure_ascii=True, separators=(",", ":")) + "\n")


def packet(line):
    try:
        value = json.loads(line)
        return value if isinstance(value, dict) else {}
    except (TypeError, ValueError):
        return {}


def public_id(value):
    if isinstance(value, str) and re.fullmatch(r"[A-Za-z0-9._-]{1,120}", value):
        return value
    return ""


def key(value):
    return json.dumps(value, sort_keys=True)


def reply_value(row):
    result = row.get("result")
    if not isinstance(result, dict) or not result.get("success"):
        return {}
    content = result.get("contentItems") or []
    if not content or not isinstance(content[0], dict):
        return {}
    return packet(content[0].get("text", ""))


def forward_to_child():
    global role, thread_request, red_sent, edit_applied
    try:
        for line in sys.stdin.buffer:
            row = packet(line)
            with guard:
                if cut:
                    break
                if row.get("method") == "thread/start":
                    params = row.get("params") or {}
                    tools = {tool.get("name") for tool in params.get("dynamicTools", [])}
                    if "bean_delegate" in tools and "bean_go_test" not in tools:
                        role = "main"
                    elif "bean_go_test" in tools and "bean_delegate" not in tools:
                        role = "worker"
                    thread_request = key(row.get("id"))
                    event("thread_start", ephemeral=params.get("ephemeral") is True)
                call = None
                if "id" in row and "result" in row and "method" not in row:
                    call = calls.pop(key(row["id"]), None)
                child.stdin.write(line)
                child.stdin.flush()
                if role != "worker" or call is None:
                    continue
                name, path = call
                val = reply_value(row)
                if name == "bean_read_file" and path in approved_files and val.get("path") == path:
                    content = val.get("content")
                    if isinstance(content, str):
                        event("selected_file_read", path=path, sha256=hashlib.sha256(content.encode()).hexdigest())
                if name == "bean_go_test" and not red_sent:
                    raw = val.get("output")
                    if val.get("exit") == 1 and isinstance(raw, str) and "--- FAIL: TestInMonth" in raw:
                        red_sent = True
                        event("red_forwarded", go_exit=1, failing_test="TestInMonth",
                              output_sha256=hashlib.sha256(raw.encode()).hexdigest())
                if name == "bean_edit_source":
                    new_hash = val.get("sha256")
                    if isinstance(new_hash, str) and re.fullmatch("[a-f0-9]{64}", new_hash):
                        edit_applied = True
                        event("scratch_edit_forwarded", sha256=new_hash)
    except (BrokenPipeError, ValueError):
        pass
    finally:
        try:
            child.stdin.close()
        except (BrokenPipeError, ValueError):
            pass


event("real_app_server_started")
threading.Thread(target=forward_to_child, daemon=True).start()
try:
    for line in child.stdout:
        row = packet(line)
        params = row.get("params") or {}
        method = row.get("method")
        with guard:
            if thread_request is not None and "id" in row and key(row["id"]) == thread_request and "result" in row:
                result = row.get("result") or {}
                thread = public_id((result.get("thread") or {}).get("id"))
                event("thread_ready", thread_id=thread, model=public_id(result.get("model")))
                thread_request = None
            if method == "item/tool/call" and params.get("threadId") == thread and thread:
                tool = params.get("tool")
                safe_tool = tool if tool in known_tools else "other"
                if role == "worker" and red_sent and (edit_applied or tool in {"bean_go_test", "bean_submit"}):
                    if child.poll() is None:
                        cut = True
                        child.kill()
                        event("worker_child_cut", thread_id=thread, blocked_tool=safe_tool,
                              red_preceded_cut=True, scratch_edit_before_cut=edit_applied)
                        break
                arguments = params.get("arguments") or {}
                path = arguments.get("path") if isinstance(arguments, dict) else None
                calls[key(row.get("id"))] = (tool, path if path in approved_files else None)
                event("model_tool", tool=safe_tool, thread_id=thread)
        sys.stdout.buffer.write(line)
        sys.stdout.buffer.flush()
except BrokenPipeError:
    pass
finally:
    if child.poll() is None:
        try:
            child.wait(timeout=3)
        except subprocess.TimeoutExpired:
            child.terminate()
            try:
                child.wait(timeout=3)
            except subprocess.TimeoutExpired:
                child.kill()
    exit_code = child.wait()
    with guard:
        event("owned_app_server_exit", status=exit_code, injected=cut)
sys.exit(86 if cut else (exit_code if 0 <= exit_code <= 125 else 1))
