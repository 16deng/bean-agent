"""Exercise the actual bean shell through rejection and real controlling PTY cases."""
import argparse
import errno
import json
import os
from pathlib import Path
import platform
import pty
import select
import signal
import subprocess
import tempfile
import time


TIMEOUT_SECONDS = 8
PROMPT = b"bean$ "


def _base_env(work: str) -> dict:
    return {
        "PATH": "/usr/bin:/bin",
        "TERM": "xterm",
        "LC_ALL": "C",
        "PS1": PROMPT.decode("ascii"),
        "HOME": work,
    }


def _read_fd(fd: int, timeout_seconds: float) -> bytes:
    chunks = bytearray()
    until = time.monotonic() + timeout_seconds
    while time.monotonic() < until:
        wait = max(0.0, until - time.monotonic())
        ready, _, _ = select.select([fd], [], [], min(0.2, wait))
        if not ready:
            continue
        try:
            data = os.read(fd, 4096)
        except OSError as exc:
            if exc.errno != errno.EIO:
                raise
            break
        if not data:
            break
        chunks.extend(data)
    return bytes(chunks)


def _wait_with_timeout(pid: int, timeout_seconds: float) -> tuple[int, bool]:
    deadline = time.monotonic() + timeout_seconds
    stopped = False
    while time.monotonic() < deadline:
        waited_pid, status = os.waitpid(pid, os.WNOHANG | os.WUNTRACED)
        if waited_pid == 0:
            time.sleep(0.05)
            continue
        if os.WIFSTOPPED(status):
            stopped = True
            os.kill(pid, signal.SIGCONT)
            continue
        return status, stopped

    try:
        os.kill(pid, signal.SIGCONT)
    except ProcessLookupError:
        pass
    try:
        os.kill(pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    status = os.waitpid(pid, 0)[1]
    return status, stopped


def _run_non_tty(binary: str, work: str) -> dict:
    start = time.monotonic()
    proc = subprocess.Popen(
        [binary, "shell"],
        cwd=work,
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        env=_base_env(work),
        text=True,
    )
    try:
        stdout, stderr = proc.communicate(timeout=TIMEOUT_SECONDS)
    except subprocess.TimeoutExpired:
        proc.kill()
        stdout, stderr = proc.communicate()
        raise RuntimeError("non-tty rejection timed out")
    combined = (stdout or "") + (stderr or "")
    ok = proc.returncode != 0 and "foreground terminal" in combined.lower()
    if not ok:
        raise RuntimeError(f"non-tty rejection failed: rc={proc.returncode} output={combined!r}")
    return {
        "rejected": True,
        "exit_code": proc.returncode,
        "message_fragment": "foreground terminal",
        "duration_ms": int((time.monotonic() - start) * 1000),
    }


def _run_foreground_pty(binary: str, work: str) -> dict:
    pid, fd = pty.fork()
    if pid == 0:
        os.chdir(work)
        os.execve(binary, [binary, "shell"], _base_env(work))

    transcript = bytearray()
    start = time.monotonic()
    try:
        os.write(fd, b"if test -t 0; then printf 'BEAN_%s_%s\\n' PTY READY; fi\nexit 23\n")
        transcript.extend(_read_fd(fd, TIMEOUT_SECONDS))
        status, was_stopped = _wait_with_timeout(pid, TIMEOUT_SECONDS)
        exit_code = os.waitstatus_to_exitcode(status)
        marker_seen = b"BEAN_PTY_READY" in transcript
        if exit_code != 23 or not marker_seen:
            raise RuntimeError(
                f"PTY did not preserve input/exit: {exit_code} {bytes(transcript)!r}"
            )
        return {
            "real_controlling_pty": True,
            "input_observed": True,
            "typed_marker": "BEAN_PTY_READY",
            "exit_code": exit_code,
            "duration_ms": int((time.monotonic() - start) * 1000),
            "stopped_during_cleanup": was_stopped,
        }
    finally:
        os.close(fd)


def _run_background_process_group_rejection(binary: str, work: str) -> dict:
    supervisor, master = pty.fork()
    if supervisor == 0:
        # forkpty made this child the controlling terminal's foreground group.
        try:
            if os.tcgetpgrp(0) != os.getpgrp():
                os._exit(2)
            result = subprocess.run(
                [binary, "shell"], cwd=work, env=_base_env(work),
                preexec_fn=os.setpgrp, timeout=TIMEOUT_SECONDS,
            )
            os._exit(result.returncode if result.returncode >= 0 else 2)
        except (OSError, subprocess.TimeoutExpired):
            os._exit(2)
    try:
        transcript = _read_fd(master, TIMEOUT_SECONDS + 2)
        status, stopped = _wait_with_timeout(supervisor, TIMEOUT_SECONDS)
        code = os.waitstatus_to_exitcode(status)
        if code != 1 or stopped or b"foreground terminal" not in transcript.lower() or PROMPT in transcript:
            raise RuntimeError(f"background PTY was not refused: {code} {transcript!r}")
        return {"rejected": True, "exit_code": code, "shell_started": False}
    finally:
        os.close(master)


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--bean", type=Path, required=True)
    args = p.parse_args()
    binary = str(args.bean.resolve(strict=True))

    with tempfile.TemporaryDirectory(prefix="bean-pty-") as work:
        non_tty = _run_non_tty(binary, work)
        background = _run_background_process_group_rejection(binary, work)
        pty_result = _run_foreground_pty(binary, work)
        print(
            json.dumps(
                {
                    "platform": platform.system(),
                    "machine": platform.machine(),
                    "command": "bean shell",
                    "mode": "human foreground",
                    "synthetic_fixture_only": True,
                    "tmux_attach_tested": False,
                    "non_tty": non_tty,
                    "background_process_group": background,
                    "pty": pty_result,
                }
            )
        )


if __name__ == "__main__":
    main()
