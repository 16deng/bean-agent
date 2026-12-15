"""Register and recount BeanBench Coding slots from redacted JSONL. Never start a run."""

import argparse
from collections import Counter
from hashlib import sha256
import json
from pathlib import Path
import re
import sys

SCHEDULE = "3025d5d620e69012d08a7a7d49607d7dd48123dbeb2ec016e180803aab9fa4d2"
PLANNED = dict(A=24, B=24, C=24, D=12, E=12)
USAGE = ("input_tokens", "cached_tokens", "output_tokens", "cost_usd_micros")


def check(condition, message):
    if not condition:
        raise ValueError(message)


def unique(pairs):
    result = dict(pairs)
    check(len(result) == len(pairs), "duplicate JSON field")
    return result


def read_rows(data):
    for n, line in enumerate(data.splitlines(), 1):
        try:
            row = json.loads(line.decode("utf-8"), object_pairs_hook=unique)
            check(isinstance(row, dict), "expected object")
        except (ValueError, RecursionError):
            raise ValueError(f"invalid JSONL at line {n}") from None
        yield row


def schedule(data):
    check(sha256(data).hexdigest() == SCHEDULE, "expected original 96-slot schedule")
    return {row["slot"]: row for row in read_rows(data)}


def document(data):
    try:
        obj = json.loads(data.decode("utf-8"), object_pairs_hook=unique)
        check(isinstance(obj, dict), "expected object")
        return obj
    except (ValueError, RecursionError):
        raise ValueError("invalid source document") from None


def integer(value):
    return type(value) is int and value >= 0


def digest(value, size=64):
    check(isinstance(value, str) and re.fullmatch(f"[0-9a-f]{{{size}}}", value)
          and int(value, 16), "missing or invalid evidence digest")


def total(values):
    values = list(values)
    return sum(values) if values and None not in values else None


def validate(plan, rows, kind, evidence=None):
    slots, receipts = {}, set()
    protocol = None

    def source(key):
        digest(key)
        check(key not in receipts, "duplicate receipt")
        receipts.add(key)
        if kind == "real_model":
            check(evidence is not None, "real runs require --evidence")
            data = (evidence / key).read_bytes()
            check(data and sha256(data).hexdigest() == key, "source digest mismatch")
            return data

    for row in rows:
        check(row.keys() == set("kind slot block arm task_sha256 protocol_sha256 "
              "runner_commit entrypoint trace_sha256 calls wall_ns interventions "
              "grade grade_sha256".split()), "invalid record fields")
        check(row["kind"] == kind, "wrong evidence partition")
        slot = row["slot"]
        check(integer(slot) and slot in plan and slot not in slots, "unknown or duplicate slot")
        cell = plan[slot]
        check(all(row[k] == cell[k] for k in ("arm", "block", "task_sha256")),
              "wrong task, repeat or arm")
        expected = "native" if cell["arm"] == "A" else "bean"
        check(row["entrypoint"] == expected, "wrong entrypoint")
        digest(row["runner_commit"], 40)
        if protocol is None:
            protocol = row["protocol_sha256"]
            data = source(protocol)
            if data is not None:
                frozen = document(data)
                config = frozen.get("configuration")
                check(isinstance(config, dict) and config.get("usage_meter_verified") is True
                      and all(isinstance(config.get(k), str) and config[k].strip()
                              for k in ("model_version", "reasoning_effort"))
                      and isinstance(frozen.get("authorization"), dict)
                      and frozen["authorization"].get("formal_execution") is True
                      and isinstance(frozen.get("source_sha256"), dict)
                      and frozen["source_sha256"].get("schedule.jsonl") == SCHEDULE
                      and isinstance(frozen.get("bean_agent"), dict),
                      "formal protocol not frozen or authorized")
        check(row["protocol_sha256"] == protocol, "mixed experimental protocols")
        trace = source(row["trace_sha256"])
        if trace is not None:
            check(row["runner_commit"] == frozen["bean_agent"].get("formal_runner_commit"),
                  "wrong runner")
            original = document(trace)
            expected = {k: v for k, v in row.items() if k != "trace_sha256"}
            observed = {k: original[k] for k in expected if k in original}
            check(json.dumps(observed, sort_keys=True) == json.dumps(expected, sort_keys=True),
                  "trace does not match ledger")
        calls = row["calls"]
        check(isinstance(calls, list) and calls, "no model call")
        for call in calls:
            check(isinstance(call, dict) and call.keys() == {"agent", "receipt_sha256", *USAGE},
                  "invalid model call")
            check(isinstance(call["agent"], str) and call["agent"].strip(), "missing agent")
            source(call["receipt_sha256"])
            check(all(call[k] is None or integer(call[k]) for k in USAGE), "invalid usage")
            if None not in (call["input_tokens"], call["cached_tokens"]):
                check(call["cached_tokens"] <= call["input_tokens"], "invalid cached subset")
        wall = row["wall_ns"]
        check(wall is None or integer(wall), "invalid wall time")
        interventions = row["interventions"]
        if interventions is not None:
            check(isinstance(interventions, list), "expected intervention receipts")
            for receipt in interventions:
                source(receipt)
        grade = row["grade"]
        check(grade in ("pass", "fail", None), "invalid grade")
        if grade is not None or row["grade_sha256"] is not None:
            source(row["grade_sha256"])
        # Only a graded pass with a confirmed empty intervention log is autonomous.
        outcome = "failed" if grade == "fail" else "unscorable"
        if grade == "pass" and interventions == []:
            outcome = "succeeded"
        slots[slot] = dict(arm=cell["arm"], outcome=outcome, wall_ns=wall,
                           assisted_pass=grade == "pass" and bool(interventions),
                           interventions=None if interventions is None else len(interventions),
                           **{k: total(call[k] for call in calls) for k in USAGE})
    return slots


def summary(planned, slots):
    counts = Counter(s["outcome"] for s in slots)
    n = len(slots)
    passed = counts["succeeded"]
    return dict(planned=planned, executed=n, succeeded=passed, failed=counts["failed"],
                unscorable=counts["unscorable"], not_run=planned - n,
                assisted_passes=sum(s["assisted_pass"] for s in slots),
                success_rate=passed / planned if n == planned and not counts["unscorable"] else None,
                sum_slot_wall_ns=total(s["wall_ns"] for s in slots),
                **{key: total(s[key] for s in slots) for key in (*USAGE, "interventions")})


def report(plan, rows, kind, evidence=None):
    slots = validate(plan, rows, kind, evidence)
    return dict(total=summary(sum(PLANNED.values()), list(slots.values())),
                arms={arm: summary(n, [s for s in slots.values() if s["arm"] == arm])
                      for arm, n in PLANNED.items()},
                slots={k: slots[k] for k in sorted(slots)})


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("schedule", type=Path, help="original coding/schedule.jsonl")
    parser.add_argument("--ledger", type=Path, help="prior real-model JSONL")
    parser.add_argument("--evidence", type=Path, help="redacted source files named by SHA-256")
    parser.add_argument("--add", type=Path, help="new real-model JSONL")
    parser.add_argument("--save", type=Path, help="new ledger, never overwrite")
    parser.add_argument("--examples", type=Path, help="separate offline-example JSONL")
    args = parser.parse_args()
    if bool(args.add) != bool(args.save):
        parser.error("use --add and --save together")
    plan = schedule(args.schedule.read_bytes())
    rows = list(read_rows(args.ledger.read_bytes())) if args.ledger else []
    if args.add:
        batch = list(read_rows(args.add.read_bytes()))
        check(batch, "empty batch")
        rows.extend(batch)
    real = report(plan, rows, "real_model", args.evidence)
    output = dict(schedule_sha256=SCHEDULE, formal=real)
    if args.examples:
        examples = list(read_rows(args.examples.read_bytes()))
        output["offline_examples"] = report(plan, examples, "offline_example")
    if args.save:
        with args.save.open("x", encoding="utf-8") as sink:
            for row in rows:
                print(json.dumps(row, separators=(",", ":")), file=sink)
    print(json.dumps(output, separators=(",", ":")))


if __name__ == "__main__":
    try:
        main()
    except OSError as error:
        sys.exit(f"ledger or evidence I/O error ({error.errno})")
    except ValueError as error:
        sys.exit(str(error))
