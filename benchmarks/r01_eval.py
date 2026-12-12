"""Validate one uncached R01 go test -json invocation without copying its logs."""

import json
import re

PACKAGE = "github.com/16deng/bean-agent/cmd/bean"
TEST = "TestRD02DispatchReplayBaseline"
CLIENTS = (1, 8, 32)
TIMES = ("request_p50", "request_p95", "request_max", "burst_max")
SOURCE = r"workflow_dispatch_baseline_test\.go:[0-9]+: "
ENV = re.compile(SOURCE + r"local fixture: (go1\.[0-9]{1,3}(?:\.[0-9]{1,3})? "
                 r"(?:darwin|linux)/(?:amd64|arm64|386|arm|ppc64le|riscv64|s390x) "
                 r"cpu_count=[1-9][0-9]{0,5} gomaxprocs=[1-9][0-9]{0,5} "
                 r"postgres=[0-9]{1,3}\.[0-9]{1,3})(?: \([^()\n]{1,120}\))?")


def nanoseconds(value):
    match = re.fullmatch(r"(?:([1-9][0-9]{0,2})m)?(0|[1-9][0-9]{0,2})"
                         r"(?:\.([0-9]{1,9}))?(ns|µs|ms|s)", value)
    if not match:
        return -1
    minutes, whole, fraction, unit = match.groups("")
    digits = {"ns": 0, "µs": 3, "ms": 6, "s": 9}[unit]
    if len(fraction) > digits or (minutes and unit != "s") or (unit == "s" and int(whole) >= 60):
        return -1
    return int(minutes or 0) * 60_000_000_000 + int(whole + fraction.ljust(digits, "0"))


def fail(reason):
    return dict(result="fail", failure_reason=reason, samples=[], environment=None)


def reject_constant(_):
    raise ValueError("non-finite JSON number")


def unique_fields(pairs):
    fields = dict(pairs)
    if len(fields) != len(pairs):
        raise ValueError
    return fields


def evaluate(events, returncode):
    if returncode is None:
        return fail("timeout")
    if returncode != 0:
        return fail("nonzero_exit")
    if not isinstance(events, str):
        return fail("invalid_events")
    # This fixture runs serially. Each measurement belongs inside its own run/pass pair.
    expected = [("start", None), ("run", TEST), ("output", TEST)]
    for n in CLIENTS:
        expected.extend((action, f"{TEST}/clients_{n}") for action in ("run", "output", "pass"))
    expected.extend([("pass", TEST), ("pass", None)])
    samples, environment, active = [], None, None
    try:
        for line in events.splitlines():
            event = json.loads(line, object_pairs_hook=unique_fields, parse_constant=reject_constant)
            if not isinstance(event, dict) or event.get("Package") != PACKAGE or not expected:
                return fail("invalid_events")
            action, test = event.get("Action"), event.get("Test")
            if action in ("skip", "fail"):
                return fail("skipped" if action == "skip" else "test_failed")
            if action == "output":
                text = event.get("Output")
                if not isinstance(text, str) or test != active:
                    return fail("invalid_events")
                if "local fixture:" not in text and "dispatch replay:" not in text:
                    continue
            if (action, test) != expected.pop(0):
                return fail("invalid_events")
            if action != "output":
                active = test
                if action == "pass":
                    active = TEST if test and test != TEST else None
                continue
            if test == TEST:
                match = ENV.fullmatch(text.strip())
                if not match:
                    return fail("invalid_evidence")
                environment = match[1]
                continue
            n = CLIENTS[len(samples)]
            pattern = SOURCE + f"dispatch replay: clients={n} rounds=6 receipts={6 * n} "
            pattern += " ".join(name + r"=(\S+)" for name in TIMES) + " queued_per_round=1"
            match = re.fullmatch(pattern, text.strip())
            if not match:
                return fail("invalid_evidence")
            p50, p95, peak, burst = map(nanoseconds, match.groups())
            if not 0 < p50 <= p95 <= peak <= burst or (n == 1 and p95 != peak):
                return fail("invalid_evidence")
            samples.append(dict(clients=n, rounds=6, receipts=6 * n, queued_per_round=1,
                                **dict(zip(TIMES, match.groups()))))
    except (ValueError, RecursionError):
        return fail("invalid_events")
    if expected:
        return fail("invalid_events")
    return dict(result="pass", failure_reason=None, samples=samples, environment=environment)
