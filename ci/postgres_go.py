"""Run Go tests against PostgreSQL and verify the upgrade sentinel."""

import json
import os
import subprocess
import sys
import tempfile

_DSN_ENV = "BEAN_TEST_DATABASE_URL"
_SENTINEL_PACKAGE = "github.com/16deng/bean-agent/cmd/bean-server"
_SENTINEL_TEST = "TestV2WorkflowPostgresSentinel"
_SENTINEL = f"{_SENTINEL_PACKAGE}:{_SENTINEL_TEST}"
_BUILD_ACTIONS = {"build-output", "build-fail"}
_RESULT_ACTIONS = {"pass", "skip", "fail"}


def _unique_object(pairs):
    event = {}
    for key, value in pairs:
        if key in event:
            raise ValueError("duplicate JSON key")
        event[key] = value
    return event


def _reject_constant(_):
    raise ValueError("nonstandard JSON constant")


def _event_problem(event):
    if not isinstance(event, dict):
        return "expected a JSON object"
    action = event.get("Action")
    if not isinstance(action, str) or not action.strip():
        return "expected a nonempty Action string"

    scope_key = "ImportPath" if action in _BUILD_ACTIONS else "Package"
    scope = event.get(scope_key)
    if not isinstance(scope, str) or not scope.strip():
        return f"expected a nonempty {scope_key} string"

    # Accept additional fields and test actions without using them as evidence.
    for key in ("Test", "Output", "Time", "FailedBuild"):
        if key in event and not isinstance(event[key], str):
            return f"{key} must be a string"
    if "Elapsed" in event and type(event["Elapsed"]) not in (int, float):
        return "Elapsed must be a number"
    return None


def check_events(lines, output) -> bool:
    """Replay Go JSON lines and require a pass with no sentinel skip or fail."""
    dsn = os.environ.get(_DSN_ENV)
    pending = ""
    midline = False

    def replay(text):
        nonlocal pending, midline
        if not text:
            return
        midline = not text.endswith("\n")
        if dsn:
            # Keep enough overlap to redact a DSN split across Output events.
            head, match, text = (pending + text).rpartition(dsn)
            if match:
                output.write(head.replace(dsn, "[redacted]") + "[redacted]")
            cutoff = max(0, len(text) - len(dsn) + 1)
            text, pending = text[:cutoff], text[cutoff:]
        output.write(text)

    def report(message):
        replay(("\n" if midline else "") + message + "\n")

    saw_pass = False
    vetoes = set()
    first_error = None
    for number, line in enumerate(lines, 1):
        try:
            event = json.loads(
                line, object_pairs_hook=_unique_object, parse_constant=_reject_constant
            )
        except (ValueError, RecursionError):
            problem = "malformed or ambiguous JSON"
        else:
            problem = _event_problem(event)
        if problem:
            if first_error is None:
                first_error = f"ERROR: invalid go test event on line {number}: {problem}."
            continue

        replay(event.get("Output", ""))
        action = event["Action"]
        if action in _BUILD_ACTIONS:
            continue
        package = event["Package"]
        test = event.get("Test", "")
        if not test and action in _RESULT_ACTIONS:
            report(f"{action.upper()}\t{package}")
        if (package, test) == (_SENTINEL_PACKAGE, _SENTINEL_TEST):
            if action == "pass":
                saw_pass = True
            elif action in ("skip", "fail"):
                vetoes.add(action)

    if first_error:
        report(first_error)
    if vetoes:
        actions = ", ".join(sorted(vetoes))
        report(f"ERROR: PostgreSQL sentinel {_SENTINEL} reported {actions}; a clean pass is required.")
    ok = saw_pass and not first_error and not vetoes
    if ok:
        report(f"PASS: PostgreSQL sentinel {_SENTINEL}")
    elif not first_error and not vetoes:
        report(f"ERROR: missing pass event for PostgreSQL sentinel {_SENTINEL}.")
    if pending:
        output.write(pending)
    return ok


def main() -> int:
    if not os.environ.get(_DSN_ENV):
        print(f"ERROR: set {_DSN_ENV} to run the PostgreSQL Go tests.", file=sys.stderr)
        return 1

    returncode = 0
    try:
        with tempfile.TemporaryFile(mode="w+t", encoding="utf-8", newline="\n") as spool:
            try:
                # Inherit stderr; only stdout carries the event stream.
                returncode = subprocess.run(
                    ["go", "test", "-json", "-count=1", "./..."],
                    stdout=spool,
                    check=False,
                ).returncode
            except FileNotFoundError:
                print("ERROR: go executable not found; make Go available on PATH.", file=sys.stderr)
                return 127
            except OSError:
                print("ERROR: could not start go test; check that Go is executable.", file=sys.stderr)
                return 1
            spool.seek(0)
            passed = check_events(spool, sys.stdout)
            sys.stdout.flush()
    except UnicodeDecodeError:
        print("ERROR: go test stdout contains invalid UTF-8.", file=sys.stderr)
        passed = False
    except (OSError, UnicodeEncodeError):
        print("ERROR: could not spool or replay go test stdout.", file=sys.stderr)
        passed = False

    if returncode < 0:
        print(f"ERROR: go test was terminated by signal {-returncode}.", file=sys.stderr)
        return 128 - returncode
    if returncode:
        print(f"ERROR: go test exited with status {returncode}.", file=sys.stderr)
        return returncode
    return 0 if passed else 1


if __name__ == "__main__":
    sys.exit(main())
