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
        output.extend(chunk)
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
    if sys.argv[2] == "cancel":
        os.write(signal, b"c")
    else:
        os.write(signal, b"+")
        frame = read_until(master, "输入 /open".encode())
        after_notice = frame.split("输入 /open".encode(), 1)[1]
        read_until(master, prefix, after_notice)
        os.write(master, "接着写\r".encode())
    stdout, _ = process.communicate(timeout=10)
    assert process.returncode == 0, stdout
    # Darwin sets PENDIN when switching back to canonical input. Exercise the
    # next shell line (including erase) so the kernel processes pending input.
    os.write(master, b"shellx" + original[6][termios.VERASE] + b" ok\n")
    assert select.select([slave], [], [], 5)[0], "no canonical input after exit"
    assert os.read(slave, 128) == b"shell ok\n", "canonical editing did not resume"
    restored = termios.tcgetattr(slave)
    assert restored == original, (original, restored)
finally:
    process.kill()
    process.wait()
    for fd in (master, slave, trigger, signal):
        os.close(fd)
