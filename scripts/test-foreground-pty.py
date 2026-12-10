"""Exercise the actual bean shell through rejection and a real controlling PTY."""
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


def _base_env(work: str) -> dict:
    return {
        "PATH": "/usr/bin:/bin",
        "TERM": "xterm",
        "LC_ALL": "C",
        "PS1": "bean$ ",
        "HOME": work,
    }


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
    reaped = False
    start = time.monotonic()
    try:
        # The output marker spans arguments so terminal echo cannot satisfy it.
        os.write(fd, b"if test -t 0; then printf 'BEAN_%s_%s\\n' PTY READY; fi\nexit 23\n")
        until = time.monotonic() + TIMEOUT_SECONDS
        while time.monotonic() < until:
            if not select.select([fd], [], [], 0.2)[0]:
                continue
            try:
                data = os.read(fd, 4096)
            except OSError as exc:
                if exc.errno != errno.EIO:
                    raise
                break
            if not data:
                break
            transcript.extend(data)
        else:
            raise RuntimeError("foreground PTY timed out")

        _, status = os.waitpid(pid, 0)
        reaped = True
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
        }
    finally:
        os.close(fd)
        if not reaped:
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            os.waitpid(pid, 0)


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--bean", type=Path, required=True)
    args = p.parse_args()
    binary = str(args.bean.resolve(strict=True))

    with tempfile.TemporaryDirectory(prefix="bean-pty-") as work:
        non_tty = _run_non_tty(binary, work)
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
                    "pty": pty_result,
                }
            )
        )


if __name__ == "__main__":
    main()
