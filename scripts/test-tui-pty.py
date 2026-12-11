"""Drive the compiled bean CLI against the local Go acceptance fixture."""
import argparse
import errno
import fcntl
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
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
import threading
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
        read_path, write_path = os.pipe()
        self.pid, self.fd = pty.fork()
        if self.pid == 0:
            try:
                os.close(read_path)
                os.write(write_path, os.fsencode(os.ttyname(0)))
                os.close(write_path)
                fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", ROWS, width, 0, 0))
                # Parent samples the settings before allowing exec, so it
                # cannot accidentally snapshot the application's raw mode.
                os.kill(os.getpid(), signal.SIGSTOP)
                os.execve(binary, [binary, "tui"], env)
            finally:
                os._exit(125)
        os.close(write_path)
        try:
            self.slave_path = os.fsdecode(os.read(read_path, 4096))
        finally:
            os.close(read_path)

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

    def frame(self, title, *, loading=False):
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
                body = [rows[i] for i in range(len(header) + 1, first_footer) if i in rows]
                pending_label = wrapped("Loading...", self.width)
                is_loading = body in (pending_label, ["Verified file preview", *pending_label])
                if is_loading == loading:
                    return body
                continue
            if self.eof:
                break
            self.read(deadline)
        raise RuntimeError(f"missing complete frame for {title} at {self.width} columns")

    def key(self, key, title):
        os.write(self.fd, key)
        return self.frame(title)

    def finish(self, code, timeout=TIMEOUT):
        deadline = time.monotonic() + timeout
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


def select_run(tty, title, body, run):
    for key in (None, b"k", b"j"):
        if key is not None:
            body = tty.key(key, title)
        if re.search(rf">[12]/2 Issue \d+ Run {run}(?!\d)", "".join(body)):
            return body
    raise RuntimeError(f"could not select Run {run} in {title}")


def owner_case(binary, env, width, expected):
    project, issues, detail = "Project/Main discussion", "Issues", "Issue details"
    sessions, results, files = "Sessions/terminal", "Results inbox", "Project files"
    digest, input_digest, path = (expected[k] for k in ("digest", "input_digest", "path"))
    pair = "Issue 1 Run 1"
    with Terminal(binary, env, width) as tty:
        body = tty.frame(project)
        check(not termios.tcgetattr(tty.fd)[3] & (termios.ICANON | termios.ECHO),
              "interactive terminal did not enter raw mode")
        wanted = ["Thread status", '"run_count": 2', '"approval_count": 1',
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
        index = select_run(tty, issues, tty.key(b"2", issues), 1)
        check(contains(index, pair) and contains(index, "accepted / succeeded"),
              "wrong issue or run in Issues")
        detail_body = tty.key(b"\r", detail)
        for text in ("Issue 1", "Run 1", "Issue status: accepted", "Run status: succeeded",
                     "Revision 1", "Input SHA-256: " + input_digest,
                     "Result SHA-256: " + digest, "Accepted SHA-256: " + digest):
            check(contains(detail_body, text), "wrong Issue details")
        check(tty.key(b"b", issues) == index, "Back did not restore the issue index")
        check(contains(select_run(tty, detail, tty.key(b"3", detail), 1), pair),
              "Detail key did not open its index")
        check(contains(tty.key(b"\r", detail), "Result SHA-256: " + digest),
              "Detail index did not open the selected delivery")
        receipt_rows = tty.key(b"4", sessions)
        for text in ("Recorded terminal receipts only.", *(expected[k] for k in
                     ("receipt_process", "receipt_launch", "receipt_ready", "receipt_exit", "receipt_code"))):
            check(contains(receipt_rows, "".join(wrapped(text, width))), "missing native receipt data")
        inbox = select_run(tty, results, tty.key(b"5", results), 1)
        check(contains(inbox, pair) and contains(inbox, "SHA-256: " + digest),
              "wrong results inbox entry")
        escaped_file = "".join(wrapped(expected["file"], width))
        for title, preview in ((results, tty.key(b"\r", results)),):
            check_preview(preview, path, digest, input_digest, escaped_file,
                          "Issue 1 · Run 1 · Revision 1", width)
            check(tty.key(b"b", title) == inbox, "Back did not restore results")
        listing = select_run(tty, files, tty.key(b"6", files), 1)
        check(contains(listing, pair) and contains(listing, path), "wrong project file entry")
        preview = tty.key(b"\r", files)
        check_preview(preview, path, digest, input_digest, escaped_file,
                      "Issue 1 · Run 1 · Revision 1", width)
        check(tty.key(b"r", files) == preview, "refresh changed the verified preview")
        check(tty.key(b"b", files) == listing, "Back did not restore files")
        # Unsupported write-like keys must not open a prompt or change the frame.
        # The Go test separately compares authoritative state and file contents.
        for key in b"waipd:!":
            check(tty.key(bytes([key]), files) == listing, "unsupported key changed the view")
        for key, title in ((b"5", results), (b"6", files)):
            first = select_run(tty, title, tty.key(key, title), 1)
            second = select_run(tty, title, first, 2)
            check(second != first, "selection did not move to the other run")
            preview = tty.key(b"\r", title)
            check_preview(preview, expected["second_path"], expected["second_digest"],
                          expected["second_input_digest"],
                          "".join(wrapped(expected["second_file"], width)),
                          "Issue 2 · Run 2 · Revision 1", width)
            check(not contains(preview, escaped_file), "second preview showed the first run's file")
            check(tty.key(b"b", title) == second, "Back lost the second selection")
        check(contains(tty.key(b"1", project), "Thread status"), "Project key did not return")
        os.write(tty.fd, b"q")
        check(tty.finish(0) == LEAVE_ALT, "normal quit did not leave the alternate screen cleanly")


def check_preview(rows, path, digest, input_digest, escaped_file, identity, width):
    for text in ("Verified file preview", path, "Input SHA-256: " + input_digest,
                 "File SHA-256: " + digest, "".join(wrapped(identity, width))):
        check(contains(rows, text), "missing verified file identity, path, or digest")
    check("".join(rows).endswith(escaped_file), "wrong verified file text")


def changed_file_case(binary, env, expected):
    path = Path(expected["second_path"])
    original = path.read_bytes()
    changed = b"TUI_UNCONFIRMED_CHANGE\n"
    check(original == expected["second_file"].encode("utf-8"), "fixture file did not start intact")
    for key, title in ((b"5", "Results inbox"), (b"6", "Project files")):
        with Terminal(binary, env, 96) as tty:
            tty.frame("Project/Main discussion")
            select_run(tty, title, tty.key(key, title), 2)
            try:
                path.write_bytes(changed)
                rows = tty.key(b"\r", title)
                check(contains(rows, "No verified file for this selection."),
                      "preview did not reject bytes changed after selection")
                check(not contains(rows, changed.decode().strip()) and
                      not contains(rows, "File SHA-256: " + expected["second_digest"]),
                      "preview displayed unverified bytes or marked them as verified")
            finally:
                path.write_bytes(original)
            rows = tty.key(b"r", title)
            check_preview(rows, expected["second_path"], expected["second_digest"],
                          expected["second_input_digest"], "".join(wrapped(expected["second_file"], 96)),
                          "Issue 2 · Run 2 · Revision 1", 96)
            os.write(tty.fd, b"q")
            check(tty.finish(0) == LEAVE_ALT, "quit did not leave the alternate screen")


def blocked_request_cases(binary, env, target):
    ledger = "/v1/threads/ledger"
    sessions = ledger + "/native-sessions"
    startup = target != sessions
    host, _, port = env["BEAN_ADDR"].rpartition(":")
    allowed = {ledger, ledger + "/comments", sessions}

    for key in (b"q", b"\x03"):
        authorized = threading.Event()
        release = threading.Event()

        class Proxy(BaseHTTPRequestHandler):
            def do_GET(self):
                if self.path not in allowed:
                    self.send_error(404)
                    return
                upstream = http.client.HTTPConnection(host.strip("[]"), int(port), timeout=TIMEOUT)
                try:
                    headers = {}
                    if self.headers.get("Authorization") is not None:
                        headers["Authorization"] = self.headers["Authorization"]
                    upstream.request("GET", self.path, headers=headers)
                    with upstream.getresponse() as response:
                        status = response.status
                        content_type = response.getheader("Content-Type", "application/json")
                        body = response.read()
                finally:
                    upstream.close()

                if self.path == target and status == 200:
                    # The real service authorized the GET. Do not send even
                    # the response headers until after the exit assertion.
                    authorized.set()
                    release.wait()
                    return

                self.send_response(status)
                self.send_header("Content-Type", content_type)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_):
                pass

        with ThreadingHTTPServer(("127.0.0.1", 0), Proxy) as proxy:
            server = threading.Thread(target=proxy.serve_forever, daemon=True)
            server.start()
            try:
                proxy_env = dict(env, BEAN_ADDR=f"127.0.0.1:{proxy.server_port}")
                with Terminal(binary, proxy_env, 40) as tty:
                    if not startup:
                        check(contains(tty.frame("Project/Main discussion"), "Thread status"),
                              "proxied startup did not load the discussion")
                        os.write(tty.fd, b"4")
                        tty.frame("Sessions/terminal", loading=True)
                    check(authorized.wait(TIMEOUT), "proxy did not hold an authorized view response")
                    check(not termios.tcgetattr(tty.fd)[3] &
                          (termios.ICANON | termios.ECHO | termios.ISIG),
                          "blocked request was not running in raw mode")
                    os.write(tty.fd, key)
                    check(tty.finish(0, timeout=3) == (b"" if startup else LEAVE_ALT),
                          f"{key!r} did not exit cleanly while waiting for headers on {target}")
            finally:
                release.set()
                proxy.shutdown()
                server.join()


def fill_output(tty):
    # A separate slave description lets the test observe real backpressure
    # without reading the master or modifying the child's inherited flags.
    fd = os.open(tty.slave_path, os.O_WRONLY | os.O_NOCTTY | os.O_NONBLOCK)
    try:
        total = 0
        for size in (4096, 1):
            block = b"~" * size
            while total < 1024 * 1024:
                try:
                    total += os.write(fd, block)
                except BlockingIOError:
                    break
            check(total < 1024 * 1024, "PTY output did not reach backpressure")
    finally:
        os.close(fd)


def blocked_output_cases(binary, env):
    project = "Project/Main discussion"
    for key in (b"q", b"\x03", None):
        with Terminal(binary, env, 96) as tty:
            tty.frame(project)
            fill_output(tty)
            # No master reads from fill_output through the exit assertion
            # (or through the navigation burst in the recovery case).
            burst = b"j" * 1024 + b"4"
            check(os.write(tty.fd, burst) == len(burst), "PTY did not accept the navigation burst")
            if key is None:
                deadline = time.monotonic() + TIMEOUT
                header = b"\x1b[1;1HSessions/terminal | read only"
                end = f"\x1b[{ROWS};1H{FOOTER[-1]}".encode("ascii")
                while time.monotonic() < deadline:
                    tty.read(deadline)
                    start = tty.pending.rfind(CLEAR)
                    if start >= 0 and end in tty.pending[start:]:
                        frame = tty.pending[start:]
                        if frame.startswith(CLEAR + header) and b"Recorded terminal receipts only." in frame:
                            break
                else:
                    raise RuntimeError("latest complete view did not repaint after PTY backpressure")
                os.write(tty.fd, b"q")
                tty.finish(0)
                continue
            # Let the child reach a redraw before submitting the exit key.
            time.sleep(0.2)
            os.write(tty.fd, key)
            deadline = time.monotonic() + 3
            while time.monotonic() < deadline:
                pid, status = os.waitpid(tty.pid, os.WNOHANG)
                if pid:
                    tty.pid = None
                    check(os.waitstatus_to_exitcode(status) == 0, "unexpected blocked-output exit status")
                    break
                time.sleep(0.01)
            check(tty.pid is None, "bean did not exit while PTY output remained unread")
            check(termios.tcgetattr(tty.fd) == tty.before, "blocked-output exit did not restore termios")
            tty.finish(0)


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
    env["GORACE"] = "atexit_sleep_ms=0"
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
    main_token = os.environ["BEAN_TUI_TEST_MAIN"]
    owner_case(binary, dict(env, BEAN_TOKEN=main_token), 40, expected)
    changed_file_case(binary, dict(env, BEAN_TOKEN=owner), expected)
    blocked_output_cases(binary, dict(env, BEAN_TOKEN=owner))
    for target in ("/v1/threads/ledger", "/v1/threads/ledger/comments",
                   "/v1/threads/ledger/native-sessions"):
        blocked_request_cases(binary, dict(env, BEAN_TOKEN=owner), target)


if __name__ == "__main__":
    main()
