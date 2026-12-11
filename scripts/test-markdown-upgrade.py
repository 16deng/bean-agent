#!/usr/bin/env python3
"""scripts/test-markdown-upgrade.py OLD_BINARY CANDIDATE_BINARY

Requires BEAN_TEST_DATABASE_URL to point to a fresh, private test database.
The test leaves its fixture data in that database for the caller to clean up.
"""

from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import secrets
import selectors
import socket
import subprocess
import sys
import tempfile
import time


V1 = "# Upgrade\r\n\r\nCafe\u0301 — 初版\r\n".encode("utf-8")
V2 = "# Upgrade\r\n\r\nCaf\u00e9 — 改訂版".encode("utf-8")
ALIAS = "upgrade-notes"


class TestFailure(Exception):
    pass


def require(condition, message):
    if not condition:
        raise TestFailure(message)


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def wait_for_server(proc):
    deadline = time.monotonic() + 15
    pending = b""
    with selectors.DefaultSelector() as selector:
        selector.register(proc.stderr, selectors.EVENT_READ)
        while True:
            remaining = deadline - time.monotonic()
            if remaining <= 0 or not selector.select(remaining):
                raise TestFailure("server readiness timed out")
            chunk = os.read(proc.stderr.fileno(), 4096)
            require(chunk, "server exited before readiness")
            lines = (pending + chunk).split(b"\n")
            if any(b"listening" in line for line in lines[:-1]):
                return
            pending = lines[-1][-4096:]


@contextmanager
def server(binary, env, tokens):
    # Keep startup diagnostics out of test output, even on failure.
    with subprocess.Popen(
        [binary, "serve"],
        env=env,
        stdin=subprocess.DEVNULL,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.PIPE,
    ) as proc:
        try:
            wait_for_server(proc)

            def call(role, *args, data=b""):
                return subprocess.run(
                    [binary, *args],
                    env={
                        "PATH": env["PATH"],
                        "BEAN_ADDR": env["BEAN_ADDR"],
                        "BEAN_TOKEN": tokens[role],
                    },
                    input=data,
                    capture_output=True,
                    timeout=25,
                    check=False,
                )

            yield call
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait(timeout=5)


def successful(reply):
    require(reply.returncode == 0, "CLI command failed")
    return reply.stdout


def json_reply(reply):
    return json.loads(successful(reply))


def rejected(reply, error_code=None):
    require(reply.returncode > 0, "expected a CLI rejection")
    require(reply.stdout == b"", "rejected command produced stdout")
    if error_code is not None:
        require(error_code in reply.stderr, "unexpected CLI rejection reason")


def save(call, expected, data):
    receipt = json_reply(
        call("owner", "knowledge", "save", ALIAS, str(expected), data=data)
    )
    require(
        receipt == {
            "alias": ALIAS,
            "version": expected + 1,
            "sha256": sha256(data),
        },
        "Markdown save receipt did not match the input",
    )
    return receipt


def read(call, role, receipt):
    return call(
        role,
        "knowledge",
        "read",
        receipt["alias"],
        str(receipt["version"]),
        receipt["sha256"],
    )


def verify_read(call, receipt, expected):
    output = successful(read(call, "owner", receipt))
    require(output == expected, "Markdown read did not preserve exact bytes")
    require(sha256(output) == receipt["sha256"], "Markdown output digest changed")


def run_upgrade(previous, candidate, dsn, folder):
    root = Path(folder)
    (root / "reports").mkdir()
    (root / "reports" / "monthly.md").write_bytes(b"# Upgrade\n")
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        addr = f"127.0.0.1:{sock.getsockname()[1]}"

    tokens = {role: secrets.token_urlsafe(32) for role in ("owner", "main", "worker")}
    env = {
        "PATH": os.defpath if "PATH" not in os.environ else os.environ["PATH"],
        "BEAN_ADDR": addr,
        "BEAN_PROJECT_ROOT": folder,
        "BEAN_DATABASE_URL": dsn,
        **{f"BEAN_{role.upper()}_TOKEN": value for role, value in tokens.items()},
    }

    with server(previous, env, tokens) as old:
        draft = json_reply(old("main", "draft", "Upgrade", "main", "version"))
        json_reply(old("owner", "approve", "1", draft["sha256"]))
        successful(old("owner", "comment", "合成的升级前讨论"))
        baseline_status = json_reply(old("main", "status"))
        baseline_plan = json_reply(old("main", "show", "1"))
        require(baseline_plan["sha256"] == draft["sha256"], "baseline digest changed")
        require(baseline_status["approval_count"] == 1, "missing baseline approval")
        require(baseline_status["comment_count"] == 1, "missing baseline comment")

    def verify_baseline(call):
        require(
            json_reply(call("main", "status")) == baseline_status,
            "baseline status changed",
        )
        require(
            json_reply(call("main", "show", "1")) == baseline_plan,
            "baseline approved plan changed",
        )

    # Exercise the migration through the normal CLI on the old database.
    with server(candidate, env, tokens) as new:
        verify_baseline(new)
        v1 = save(new, 0, V1)
        verify_read(new, v1, V1)
        rejected(read(new, "main", v1))
        rejected(
            new("owner", "knowledge", "save", ALIAS, "0", data=V1),
            b"stale_revision",
        )
        v2 = save(new, 1, V2)
        verify_read(new, v2, V2)
        verify_baseline(new)

    with server(previous, env, tokens) as old:
        verify_baseline(old)

    with server(candidate, env, tokens) as restarted:
        verify_baseline(restarted)
        verify_read(restarted, v1, V1)
        verify_read(restarted, v2, V2)


def main():
    if len(sys.argv) != 3:
        print("usage: test-markdown-upgrade.py OLD_BINARY CANDIDATE_BINARY", file=sys.stderr)
        return 2
    dsn = os.environ.get("BEAN_TEST_DATABASE_URL")
    if not dsn:
        print("BEAN_TEST_DATABASE_URL must identify a fresh, private test database", file=sys.stderr)
        return 2
    try:
        previous, candidate = (str(Path(arg).resolve(strict=True)) for arg in sys.argv[1:])
        require(not os.path.samefile(previous, candidate), "binary paths identify the same file")
        with tempfile.TemporaryDirectory(prefix="bean-markdown-upgrade-") as folder:
            run_upgrade(previous, candidate, dsn, folder)
    except TestFailure as exc:
        # TestFailure messages are fixed strings; never print captured data.
        print(f"Markdown upgrade failed: {exc}", file=sys.stderr)
        return 1
    except subprocess.TimeoutExpired:
        print("Markdown upgrade failed: subprocess timed out", file=sys.stderr)
        return 1
    except KeyboardInterrupt:
        print("Markdown upgrade interrupted", file=sys.stderr)
        return 130
    except Exception:
        # Parsing and subprocess exceptions can carry sensitive input or output.
        print("Markdown upgrade failed: setup, process, or response error", file=sys.stderr)
        return 1
    print("Markdown upgrade passed: baseline preserved and both exact versions survived restart")
    return 0


if __name__ == "__main__":
    sys.exit(main())
