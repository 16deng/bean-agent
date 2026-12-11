"""Drive the compiled bean CLI against the local Go acceptance fixture."""
import argparse
import errno
import fcntl
import ipaddress
import json
import os
from pathlib import Path
import pty
import re
import select
import signal
import struct
import termios
import time
import unicodedata


ROWS = 48
TIMEOUT = 8
CLEAR = b"\x1b[H\x1b[2J"
ENTER_ALT = b"\x1b[?1049h"
LEAVE_ALT = b"\x1b[?1049l"
CURSOR = re.compile(rb"\x1b\[(\d+);1H")
FOOTER = [
    "1 Project | 2 Issues | 3 Detail",
    "4 Sessions | 5 Results | 6 Files",
    "j/k Move | Enter Open",
    "b Back | r Refresh | q Quit",
]


def check(ok, message):
    if not ok:
        raise RuntimeError(message)


def wrapped(text, width):
    rows = []
    row = ""
    used = 0
    columns = width - 1
    for char in text:
        if char == "\n":
            rows.append(row)
            row, used = "", 0
            continue
        if char.isprintable() and unicodedata.east_asian_width(char) in ("W", "F"):
            if used + 2 > columns:
                rows.append(row)
                row, used = "", 0
            row += char
            used += 2
            continue
        for cell in char if " " <= char <= "~" else f"\\u{{{ord(char):04X}}}":
            if used == columns:
                rows.append(row)
                row, used = "", 0
            row += cell
            used += 1
    rows.append(row)
    return rows


class Terminal:
    def __init__(self, binary, env, width):
        self.width = width
        self.pending = bytearray()
        self.eof = False
        self.pid, self.fd = pty.fork()
        if self.pid == 0:
            try:
                fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", ROWS, width, 0, 0))
                # Parent samples the settings before allowing exec, so it
                # cannot accidentally snapshot the application's raw mode.
                os.kill(os.getpid(), signal.SIGSTOP)
                os.execve(binary, [binary, "tui"], env)
            finally:
                os._exit(125)

    def __enter__(self):
        try:
            _, status = os.waitpid(self.pid, os.WUNTRACED)
            if not os.WIFSTOPPED(status):
                self.pid = None
                raise RuntimeError("could not initialize controlling PTY")
            self.before = termios.tcgetattr(self.fd)
            os.kill(self.pid, signal.SIGCONT)
            return self
        except BaseException:
            self.__exit__(None, None, None)
            raise

    def __exit__(self, *_):
        try:
            if self.pid is not None:
                try:
                    os.kill(self.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                os.waitpid(self.pid, 0)
        finally:
            os.close(self.fd)

    def read(self, deadline):
        if self.eof:
            return
        wait = max(0, min(0.1, deadline - time.monotonic()))
        ready, _, _ = select.select([self.fd], [], [], wait)
        if ready:
            try:
                data = os.read(self.fd, 65536)
            except OSError as exc:
                if exc.errno != errno.EIO:
                    raise
                data = b""
            self.eof = not data
            self.pending.extend(data)

    def frame(self, title):
        deadline = time.monotonic() + TIMEOUT
        footer = wrapped("\n".join(FOOTER), self.width)
        end = f"\x1b[{ROWS};1H{footer[-1]}".encode("ascii")
        while time.monotonic() < deadline:
            start = self.pending.find(CLEAR)
            finish = self.pending.find(end, start + len(CLEAR)) if start >= 0 else -1
            if finish >= 0:
                finish += len(end)
                raw = bytes(self.pending[start + len(CLEAR):finish])
                prefix = bytes(self.pending[:start])
                del self.pending[:finish]
                check(prefix == (ENTER_ALT if not hasattr(self, "drew") else b""),
                      "unexpected bytes before frame")
                self.drew = True
                fields = CURSOR.split(raw)
                check(fields[0] == b"", "frame lacks initial cursor position")
                rows = {}
                previous = 0
                for i in range(1, len(fields), 2):
                    row, data = int(fields[i]), fields[i + 1]
                    check(previous < row <= ROWS, "invalid frame row")
                    value = data.decode("utf-8")
                    check(all(c.isprintable() for c in value), "frame contains nonprintable text")
                    cells = sum(2 if unicodedata.east_asian_width(c) in ("W", "F") else 1 for c in value)
                    check(cells < self.width, "frame exceeds the PTY width")
                    rows[row] = value
                    previous = row
                header = wrapped(title + " | read only", self.width)
                check([rows.get(i) for i in range(1, len(header) + 1)] == header,
                      f"wrong heading: expected {title}")
                first_footer = ROWS - len(footer) + 1
                check([rows.get(i) for i in range(first_footer, ROWS + 1)] == footer,
                      "wrong keyboard footer")
                return [rows[i] for i in range(len(header) + 1, first_footer) if i in rows]
            if self.eof:
                break
            self.read(deadline)
        raise RuntimeError(f"missing complete frame for {title} at {self.width} columns")

    def key(self, key, title):
        os.write(self.fd, key)
        return self.frame(title)

    def finish(self, code):
        deadline = time.monotonic() + TIMEOUT
        while time.monotonic() < deadline and (self.pid is not None or not self.eof):
            self.read(deadline)
            if self.pid is not None:
                pid, status = os.waitpid(self.pid, os.WNOHANG)
                if pid:
                    self.pid = None
                    check(os.waitstatus_to_exitcode(status) == code, "unexpected bean exit status")
        check(self.pid is None and self.eof, "bean did not exit promptly")
        check(termios.tcgetattr(self.fd) == self.before, "terminal settings were not restored")
        return bytes(self.pending)


def contains(rows, text):
    # Joining without separators also recognizes values split by cell wrapping.
    return text in "".join(rows)


def owner_case(binary, env, width, expected):
    project, issues, detail = "Project/Main discussion", "Issues", "Issue details"
    sessions, results, files = "Sessions/terminal", "Results inbox", "Project files"
    digest, input_digest, path = (expected[k] for k in ("digest", "input_digest", "path"))
    pair = "Issue 1 Run 1"
    with Terminal(binary, env, width) as tty:
        body = tty.frame(project)
        check(not termios.tcgetattr(tty.fd)[3] & (termios.ICANON | termios.ECHO),
              "interactive terminal did not enter raw mode")
        wanted = ["Thread status", '"run_count": 1', '"approval_count": 1',
                  "Comments", expected["owner_comment"], expected["main_comment"]]
        seen = set()
        for attempt in range(201):
            seen.update(item for item in wanted if contains(body, item))
            if len(seen) == len(wanted):
                break
            if attempt == 200:
                raise RuntimeError("missing fixture status or original comments")
            next_body = tty.key(b"j", project)
            check(next_body != body, "discussion ended before expected fixture data appeared")
            body = next_body
        tty.key(b"k", project)
        index = tty.key(b"2", issues)
        check(contains(index, pair) and contains(index, "accepted / succeeded"),
              "wrong issue or run in Issues")
        detail_body = tty.key(b"\r", detail)
        for text in ("Issue 1", "Run 1", "Issue status: accepted", "Run status: succeeded",
                     "Revision 1", "Input SHA-256: " + input_digest,
                     "Result SHA-256: " + digest, "Accepted SHA-256: " + digest):
            check(contains(detail_body, text), "wrong Issue details")
        check(tty.key(b"b", issues) == index, "Back did not restore the issue index")
        check(contains(tty.key(b"3", detail), pair), "Detail key did not open its index")
        check(contains(tty.key(b"\r", detail), "Result SHA-256: " + digest),
              "Detail index did not open the selected delivery")
        check(contains(tty.key(b"4", sessions), "Recorded terminal receipts only."),
              "missing recorded-session view")
        inbox = tty.key(b"5", results)
        check(contains(inbox, pair) and contains(inbox, "SHA-256: " + digest),
              "wrong results inbox entry")
        escaped_file = "".join(wrapped(expected["file"], width))
        for title, preview in ((results, tty.key(b"\r", results)),):
            check_preview(preview, path, digest, input_digest, escaped_file)
            check(tty.key(b"b", title) == inbox, "Back did not restore results")
        listing = tty.key(b"6", files)
        check(contains(listing, pair) and contains(listing, path), "wrong project file entry")
        preview = tty.key(b"\r", files)
        check_preview(preview, path, digest, input_digest, escaped_file)
        check(tty.key(b"r", files) == preview, "refresh changed the verified preview")
        check(tty.key(b"b", files) == listing, "Back did not restore files")
        # Unsupported write-like keys must not open a prompt or change the frame.
        # The Go test separately compares authoritative state and file contents.
        for key in b"waipd:!":
            check(tty.key(bytes([key]), files) == listing, "unsupported key changed the view")
        check(contains(tty.key(b"1", project), "Thread status"), "Project key did not return")
        os.write(tty.fd, b"q")
        check(tty.finish(0) == LEAVE_ALT, "normal quit did not leave the alternate screen cleanly")


def check_preview(rows, path, digest, input_digest, escaped_file):
    for text in ("Verified file preview", path, "Input SHA-256: " + input_digest,
                 "File SHA-256: " + digest, escaped_file):
        check(contains(rows, text), "missing verified file data or digest")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--bean", type=Path, required=True)
    binary = str(parser.parse_args().bean.resolve(strict=True))
    addr = os.environ["BEAN_ADDR"]
    host, _, port = addr.rpartition(":")
    check(ipaddress.ip_address(host.strip("[]")).is_loopback and 0 < int(port) < 65536,
          "expected a local fixture address")
    expected = json.loads(os.environ["BEAN_TUI_TEST_EXPECT"])
    env = {k: os.environ[k] for k in ("PATH", "HOME", "TERM", "LC_ALL", "BEAN_ADDR")}
    owner = os.environ["BEAN_TUI_TEST_OWNER"]
    worker = os.environ["BEAN_TUI_TEST_WORKER"]
    for width in (32, 40, 96):
        with Terminal(binary, dict(env, BEAN_TOKEN=worker), width) as tty:
            output = tty.finish(1)
            check(b"cannot open ledger discussion" in output and b"\x1b" not in output,
                  "worker was not denied before drawing")
            for text in ("Thread status", "Project/Main discussion", expected["owner_comment"],
                         expected["main_comment"], expected["path"], expected["digest"]):
                check(text.encode("utf-8") not in output, "worker saw project data")
        owner_case(binary, dict(env, BEAN_TOKEN=owner), width, expected)


if __name__ == "__main__":
    main()
