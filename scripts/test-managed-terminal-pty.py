"""Drive real Bean frontends through controlling PTYs with a fixed program."""

import argparse
from contextlib import ExitStack
import errno
import json
import os
from pathlib import Path
import pty
import re
import select
import signal
import subprocess
import termios
import time


TIMEOUT = 8
ATTACHED = rb"managed terminal ([0-9a-f]{32}) pid ([0-9]+) \(Ctrl-\] to detach\)"


class Frontend:
    def __init__(self, args, env):
        read_gate, write_gate = os.pipe()
        self.pid, self.fd = pty.fork()
        if self.pid == 0:
            try:
                os.close(write_gate)
                if os.read(read_gate, 1) != b"1":
                    os._exit(124)
                os.close(read_gate)
                os.execve(args[0], args, env)
            finally:
                os._exit(125)
        os.close(read_gate)
        self.original = termios.tcgetattr(self.fd)
        os.write(write_gate, b"1")
        os.close(write_gate)
        self.output = bytearray()
        self.consumed = 0
        self.status = None

    def expect(self, pattern):
        deadline = time.monotonic() + TIMEOUT
        pattern = re.compile(pattern)
        while True:
            if match := pattern.search(self.output, self.consumed):
                self.consumed = match.end()
                return match
            wait = max(0, deadline - time.monotonic())
            if not select.select([self.fd], [], [], wait)[0]:
                break
            try:
                chunk = os.read(self.fd, 4096)
            except OSError as error:
                if error.errno != errno.EIO:
                    raise
                break
            if not chunk:
                break
            self.output.extend(chunk)
        raise AssertionError(f"expected {pattern!r}, received {self.output!r}")

    def send(self, data):
        if os.write(self.fd, data) != len(data):
            raise RuntimeError("short frontend input")

    def wait(self):
        deadline = time.monotonic() + TIMEOUT
        while self.status is None:
            pid, status = os.waitpid(self.pid, os.WNOHANG)
            if pid:
                self.status = os.waitstatus_to_exitcode(status)
                break
            if time.monotonic() >= deadline:
                raise TimeoutError(f"frontend did not exit: {self.output!r}")
            time.sleep(0.02)
        return self.status

    def wait_raw(self):
        deadline = time.monotonic() + TIMEOUT
        while termios.tcgetattr(self.fd)[3] & (termios.ICANON | termios.ECHO):
            if time.monotonic() >= deadline:
                raise TimeoutError("frontend did not switch to raw mode")
            time.sleep(0.01)

    def close(self):
        if self.status is None:
            try:
                os.kill(self.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            _, status = os.waitpid(self.pid, 0)
            self.status = os.waitstatus_to_exitcode(status)
        os.close(self.fd)


def exercise(bean, project):
    env = {key: os.environ[key] for key in ["PATH", "LC_ALL", "TERM", "BEAN_TERMINAL_SOCKET"]}
    owner = os.environ["BEAN_OWNER_TOKEN"]
    main = os.environ["BEAN_MAIN_TOKEN"]
    worker = os.environ["BEAN_WORKER_TOKEN"]

    def call(token, *args):
        return subprocess.run([bean, "terminal", *args], env=env | {"BEAN_TOKEN": token},
                              capture_output=True, check=False, timeout=TIMEOUT)

    def status(session):
        result = call(owner, "status", session)
        assert result.returncode == 0, result.stderr
        return json.loads(result.stdout)

    def detached(session, child):
        deadline = time.monotonic() + TIMEOUT
        while True:
            current = status(session)
            assert current["pid"] == child and current["exit_code"] is None, current
            if not current["attached"]:
                return
            if time.monotonic() >= deadline:
                raise TimeoutError("owner could not reconnect")
            time.sleep(0.03)

    with ExitStack() as cleanups:
        def front(token, *args):
            instance = Frontend([bean, "terminal", *args], env | {"BEAN_TOKEN": token})
            cleanups.callback(instance.close)
            return instance

        launches = project / "launches"
        for action in ("start", "attach"):
            non_tty = call(owner, action)
            assert non_tty.returncode == 1 and b"requires a foreground terminal" in non_tty.stderr, non_tty.stderr
        unauthorized = front(main, "start")
        unauthorized.expect(rb"owner authority not confirmed")
        assert unauthorized.wait() == 1 and not launches.exists()
        absent = front(owner, "attach")
        absent.expect(rb"managed terminal session not found")
        assert absent.wait() == 1 and absent.original == termios.tcgetattr(absent.fd)
        assert not launches.exists()

        original = front(owner, "start")
        handle, process = original.expect(ATTACHED).groups()
        session, child = handle.decode(), int(process)
        original.wait_raw()
        child_line = str(child).encode()
        original.expect(rb"CHILD " + child_line + rb" READY")
        original.send(b"heat\nreport\n")
        original.expect(rb"STATE " + child_line + rb" warm")

        unreadable = call(worker, "status", session)
        assert unreadable.returncode == 1 and b"owner authority not confirmed" in unreadable.stderr
        for requested in ((), (session,)):
            conflict = front(owner, "attach", *requested)
            conflict.expect(rb"managed terminal already attached")
            assert conflict.wait() == 1 and conflict.original == termios.tcgetattr(conflict.fd)
        duplicate = front(owner, "start")
        duplicate.expect(rb"managed terminal already exists")
        assert duplicate.wait() == 1
        wrong_id = "0" * 32 if session != "0" * 32 else "f" * 32
        unknown = front(owner, "attach", wrong_id)
        unknown.expect(rb"managed terminal session not found")
        assert unknown.wait() == 1
        os.kill(original.pid, signal.SIGKILL)
        assert original.wait() == -signal.SIGKILL
        detached(session, child)

        unauthorized_attach = front(worker, "attach")
        unauthorized_attach.expect(rb"owner authority not confirmed")
        assert unauthorized_attach.wait() == 1
        for invalid_id in ("", "invalid"):
            invalid = front(owner, "attach", invalid_id)
            invalid.expect(rb"usage: bean terminal .*attach \[SESSION_ID\]")
            assert invalid.wait() == 1 and invalid.original == termios.tcgetattr(invalid.fd)

        second = front(owner, "attach")
        assert second.expect(ATTACHED).groups() == (handle, process)
        second.wait_raw()
        second.send(b"report\n")
        second.expect(rb"STATE " + child_line + rb" warm")
        second.send(b"change\nreport\n")
        second.expect(rb"STATE " + child_line + rb" hot")
        second.send(b"\x1d")  # Ctrl-], the client detach key
        assert second.wait() == 0 and second.original == termios.tcgetattr(second.fd)
        detached(session, child)

        finishing = front(owner, "attach", session)
        assert finishing.expect(ATTACHED).groups() == (handle, process)
        finishing.wait_raw()
        finishing.send(b"finish\nreport\n")
        finishing.expect(rb"GOODBYE " + child_line + rb" hot")
        finishing.expect(rb"pid " + child_line + rb" exited 23")
        assert finishing.wait() == 23 and finishing.original == termios.tcgetattr(finishing.fd)
        exited = status(session)
        assert exited == {"id": session, "pid": child, "attached": False, "exit_code": 23}, exited
        for requested in ((), (session,)):
            ended = front(owner, "attach", *requested)
            ended.expect(rb"managed terminal " + handle + rb" pid " + child_line + rb" exited 23")
            assert ended.wait() == 23 and ended.original == termios.tcgetattr(ended.fd)
            assert launches.read_text() == f"{child}\n"

        final = front(owner, "start")
        handle2, process2 = final.expect(ATTACHED).groups()
        assert handle2 != handle and process2 != process
        final.wait_raw()
        final.expect(rb"CHILD " + process2 + rb" READY")
        final.send(b"\x1d")
        assert final.wait() == 0 and final.original == termios.tcgetattr(final.fd)
        detached(handle2.decode(), int(process2))
        assert call(owner, "status", session).returncode == 1
        stale = front(owner, "attach", session)
        stale.expect(rb"managed terminal session not found")
        assert stale.wait() == 1 and not status(handle2.decode())["attached"]
    return {"original_pid": child, "initial_state": "warm", "reconnected_state": "warm",
            "final_state": "hot", "exit_code": 23, "cleanup_pid": int(process2),
            "reconnected_without_id": True, "stale_id_rejected": True,
            "foreground_restored": True, "fixture_only": True}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bean", required=True)
    parser.add_argument("--bound", type=Path, required=True)
    options = parser.parse_args()
    print(json.dumps(exercise(options.bean, options.bound)))
