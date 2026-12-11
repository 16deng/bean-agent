"""Run only fixed native-launch fixtures on a real controlling PTY."""

import argparse
import errno
import json
import os
from pathlib import Path
import pty
import re
import select
import signal
import subprocess
import sys
import tempfile
import time


TIMEOUT = 8
ARG = 'literal argument; not shell source'
READY = b'FIXTURE_WAITING_FOR_INPUT'
PAYLOAD = b'fixed-pty-input\n'
INTERRUPTED = b'FIXTURE_CAUGHT_INT'
FIXTURE = r'''#!/bin/sh
set -eu
printf 'started\n' > ./started
test "$0" = "$PWD/fixture.sh"
test "$#" -eq 1
test "$1" = 'literal argument; not shell source'
test "$(pwd -P)" = "$PWD"
test -t 0 && test -t 1 && test -t 2 || exit 80
test -z "${BEAN_TOKEN+x}${BEAN_OWNER_TOKEN+x}${BEAN_MAIN_TOKEN+x}"
test -z "${BEAN_ADDR+x}${BEAN_DATABASE_URL+x}${OPENAI_API_KEY+x}"
printf 'FIXTURE_PID=%s\n' "$$"
case "$PWD" in
    */handshake)
        ../bean native-handshake >/dev/null 2>&1
        ../bean native-handshake >/dev/null 2>&1
        ;;
    */early-exit)
        ../bean native-handshake >/dev/null 2>&1
        exit 17
        ;;
    */ctrl-c)
        ../bean native-handshake >/dev/null 2>&1
        trap 'printf "%s\n" FIXTURE_CAUGHT_INT; exit 130' INT
        ;;
    */no-handshake)
        printf '{"kind":"ready","cli":"fixture","pid":%s}\n' "$$"
        ;;
    *) exit 81 ;;
esac
printf 'FIXTURE_WAITING_FOR_INPUT\n'
IFS= read -r input
test "$input" = fixed-pty-input
printf 'FIXTURE_INPUT_ACCEPTED\n'
exit 23
'''


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def run_pty(argv, cwd, env, input_bytes):
    pid, master = pty.fork()
    if pid == 0:
        try:
            os.chdir(cwd)
            if os.tcgetpgrp(0) != os.getpgrp():
                os._exit(125)
            # Keep the session leader alive while bean uses the foreground PTY.
            # Catch INT here so the wrapper reports bean's observed status.
            os.execve('/bin/sh', ['/bin/sh', '-c',
                                  'trap ":" INT; "$@"; exit $?', *argv], env)
        except BaseException:
            os._exit(125)

    deadline = time.monotonic() + TIMEOUT
    transcript = bytearray()
    sent = False
    reaped = False
    try:
        while True:
            remaining = deadline - time.monotonic()
            require(remaining > 0, 'PTY output timed out')
            readable, _, _ = select.select([master], [], [], remaining)
            if not readable:
                continue
            try:
                chunk = os.read(master, 4096)
            except OSError as exc:
                if exc.errno != errno.EIO:
                    raise
                chunk = b''
            if not chunk:
                break
            transcript.extend(chunk)
            require(len(transcript) <= 65536, 'unexpected volume of PTY output')
            if input_bytes is not None and not sent and READY in transcript:
                require(os.write(master, input_bytes) == len(input_bytes), 'short PTY input write')
                sent = True
        while time.monotonic() < deadline:
            waited, status = os.waitpid(pid, os.WNOHANG | os.WUNTRACED)
            if waited:
                require(not os.WIFSTOPPED(status), 'foreground shell stopped')
                reaped = True
                return os.waitstatus_to_exitcode(status), bytes(transcript), sent
            time.sleep(0.02)
        raise RuntimeError('foreground shell did not exit')
    finally:
        if not reaped:
            for kill in (lambda: os.killpg(pid, signal.SIGKILL),
                         lambda: os.kill(pid, signal.SIGKILL)):
                try:
                    kill()
                except ProcessLookupError:
                    pass
            os.waitpid(pid, 0)
        os.close(master)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--bean', type=Path, required=True)
    parser.add_argument('--mode', choices=('handshake', 'no-handshake', 'wrong-role',
                                          'non-tty', 'early-exit', 'ctrl-c'), required=True)
    args = parser.parse_args()
    bean = args.bean.resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix='bean-native-') as tmp:
        root = Path(tmp).resolve()
        (root / 'bean').symlink_to(bean)
        work = root / args.mode
        work.mkdir()
        program = work / 'fixture.sh'
        program.write_text(FIXTURE, encoding='ascii')
        program.chmod(0o700)
        token_key = 'BEAN_MAIN_TOKEN' if args.mode == 'wrong-role' else 'BEAN_OWNER_TOKEN'
        env = {
            'PATH': '/usr/bin:/bin', 'LC_ALL': 'C', 'TERM': 'xterm',
            'HOME': str(root), 'PWD': str(work),
            'BEAN_ADDR': os.environ['BEAN_ADDR'],
            'BEAN_TOKEN': os.environ[token_key],
            'BEAN_OWNER_TOKEN': os.environ['BEAN_OWNER_TOKEN'],
            'BEAN_MAIN_TOKEN': os.environ['BEAN_MAIN_TOKEN'],
            # Synthetic canaries must not make it into the child environment.
            'BEAN_DATABASE_URL': 'synthetic-not-a-dsn',
            'OPENAI_API_KEY': 'synthetic-not-an-api-key',
        }
        argv = [str(bean), 'native-run', '--cli', 'fixture', '--', str(program), ARG]
        sentinel = work / 'started'
        pid = 0
        if args.mode == 'non-tty':
            result = subprocess.run(argv, cwd=work, env=env, input=b'',
                                    capture_output=True, timeout=TIMEOUT)
            output = (result.stdout + result.stderr).lower()
            require(result.returncode > 0 and b'foreground terminal' in output
                    and not sentinel.exists(), 'non-tty launch was not refused before start')
        else:
            input_bytes = {
                'handshake': PAYLOAD,
                'no-handshake': PAYLOAD,
                'ctrl-c': b'\x03',
            }.get(args.mode)
            # $0 is a fixed shell label; $@ is the exact executable argv.
            code, output, sent = run_pty(['native-launch-parent', *argv], work, env, input_bytes)
            if args.mode == 'wrong-role':
                require(0 < code < 125 and b'scope_denied' in output.lower()
                        and not sentinel.exists(), 'main was not refused before child start')
            else:
                if args.mode == 'early-exit':
                    require(code == 17 and not sent and READY not in output,
                            'fixture did not exit 17 without waiting for input')
                elif args.mode == 'ctrl-c':
                    require(code == 130 and sent and INTERRUPTED in output
                            and b'FIXTURE_INPUT_ACCEPTED' not in output,
                            'PTY Ctrl-C did not run the fixture trap and return 130')
                else:
                    require(code == 23 and sent and b'FIXTURE_INPUT_ACCEPTED' in output,
                            'fixture did not complete its PTY, argv, cwd, environment and input checks')
                require(sentinel.exists(), 'fixture did not start')
                matches = re.findall(rb'(?m)^FIXTURE_PID=([1-9][0-9]*)\r?$', output)
                require(len(matches) == 1, 'missing or repeated fixture PID')
                pid = int(matches[0])
        print(json.dumps({'pid': pid}))


if __name__ == '__main__':
    try:
        main()
    except RuntimeError as exc:
        # Only harness-authored messages are RuntimeErrors here.
        print(str(exc), file=sys.stderr)
        sys.exit(1)
    except (OSError, KeyError, subprocess.TimeoutExpired) as exc:
        # Do not dump argv, environment or captured child output.
        print('native launch harness failed: ' + type(exc).__name__, file=sys.stderr)
        sys.exit(1)
