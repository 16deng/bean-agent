"""Complete a delivery between keystrokes on the interactive live-code input."""
import os
import fcntl
import pty
import select
import subprocess
import struct
import sys
import termios
import time


def read_until(fd, expected, initial=b""):
    output = bytearray(initial)
    deadline = time.monotonic() + 10
    while expected not in output:
        timeout = deadline - time.monotonic()
        if timeout <= 0 or not select.select([fd], [], [], timeout)[0]:
            raise AssertionError(f"missing {expected!r} in {bytes(output)!r}")
        chunk = os.read(fd, 8192)
        if not chunk:
            raise EOFError(bytes(output))
        # Answer the terminal editor's cursor-position query as xterm would.
        prev = len(output)
        output.extend(chunk)
        if b"\x1b[6n" in output[max(0, prev - 3):]:
            os.write(fd, b"\x1b[1;1R")
    return bytes(output)


master, slave = pty.openpty()
fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 90, 0, 0))
original = termios.tcgetattr(slave)
trigger, signal = os.pipe()
process = subprocess.Popen(
    [sys.argv[1], "-test.run=^TestLiveDeliveryDraftPTY$"],
    stdin=slave, stderr=slave, stdout=subprocess.PIPE, pass_fds=(trigger,),
    env=dict(os.environ, TERM="xterm", BEAN_TEST_LIVE_DRAFT_FD=str(trigger)),
)
try:
    read_until(master, b"> ")
    prefix = "第一句".encode()
    os.write(master, prefix)
    read_until(master, "句".encode())
    os.write(signal, b"+")
    frame = read_until(master, "输入 /open".encode())
    after_notice = frame.split("输入 /open".encode(), 1)[1]
    read_until(master, prefix, after_notice)
    os.write(master, "接着写\r".encode())
    stdout, _ = process.communicate(timeout=10)
    assert process.returncode == 0, stdout
    assert termios.tcgetattr(slave) == original, "terminal mode changed"
finally:
    process.kill()
    process.wait()
    for fd in (master, slave, trigger, signal):
        os.close(fd)
