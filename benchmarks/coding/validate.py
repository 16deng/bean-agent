"""Validate the immutable BeanBench Coding plan offline. Never launch an experiment."""
import argparse
import hashlib
import json
import sys
from collections import Counter
from pathlib import Path

ROOT = Path(__file__).resolve().parent
SOURCE = {
    "tasks.jsonl": "43789ee6faa304852d762416b0687790658341ecff259db05e4c6beacc11f37a",
    "schedule.jsonl": "3025d5d620e69012d08a7a7d49607d7dd48123dbeb2ec016e180803aab9fa4d2",
    "plan.py": "ca672a4d904f4ceb0dee0467e379effe4e3b926265badd03110bdb53d247f0ea",
}
CSV_BASE = {
    "commit": "383adfb5d171ffb35ecaab6b9f956385785edec1",
    "tree": "08ad1cc5f31cf07930c68e3e837151b4c69138ca",
    "bundle_sha256": "ab3bd45071a4f7f894d939c825277d8b22c0413565690f9ee2116c8057e54105",
}
ALLOCATION = {"A": 24, "B": 24, "C": 24, "D": 12, "E": 12}
ABLATIONS = ["L1-03", "L2-02", "L3-01", "L3-03", "L4-01", "L4-02"]


def digest(data):
    return hashlib.sha256(data).hexdigest()


def read_file(path):
    if path.is_symlink() or not path.is_file():
        raise ValueError(f"{path.name}: expected a regular file")
    return path.read_bytes()


def build(root, source):
    data = read_file(root / "schedule.jsonl")
    if digest(data) != SOURCE["schedule.jsonl"]:
        raise ValueError("schedule.jsonl: source SHA-256 mismatch")
    rows = [json.loads(line) for line in data.splitlines()]
    ids = [f"L{i}-{j:02d}" for i in range(1, 5) for j in range(1, 4)]
    hashes = {r["task"]: r["task_sha256"] for r in rows}
    if source is not None:
        # The evaluator's task text and future-stage requirements remain private.
        raw = read_file(source)
        if digest(raw) != SOURCE["tasks.jsonl"]:
            raise ValueError("tasks.jsonl: source SHA-256 mismatch")
        lines = raw.splitlines()
        if [json.loads(line)["id"] for line in lines] != ids:
            raise ValueError("invalid task order")
        if [digest(line) for line in lines] != [hashes[t] for t in ids]:
            raise ValueError("invalid task SHA-256")
    tasks = {}
    for task in ids:
        tasks[task] = {
            "task_sha256": hashes[task],
            "baseline": CSV_BASE if task == "L1-01" else None,
            "stage_inputs_sha256": None,
            "isolated_judge_sha256": None,
        }
    if len(tasks) != 12 or Counter(r["arm"] for r in rows) != ALLOCATION:
        raise ValueError("invalid task or arm totals")
    cases = []
    for slot, row in enumerate(rows, 1):
        task, repeat, arm = row["task"], row["repeat"], row["arm"]
        block = f"{task}-r{repeat}"
        if (row["slot"] != slot or row["block"] != block or row["seed"] != 20261212
                or row["task_sha256"] != tasks[task]["task_sha256"]
                or row["state"] != "planned"):
            raise ValueError(f"invalid schedule at slot {slot}")
        cases.append(f"{block}-{arm}")
    expected = {f"{t}-r{r}-{a}" for t in tasks for r in (1, 2)
                for a in ("ABCDE" if t in ABLATIONS else "ABC")}
    if len(set(cases)) != len(cases) or set(cases) != expected:
        raise ValueError("wrong pairings, missing or duplicate cases")
    manifest = {
        "schema": "beanbench-coding/planned-v1",
        "source_zip_sha256": "d9ade35443271a08875cb075f83ca25bc559ec6f10d38e0ccf891a9a08c3e330",
        "source_sha256": SOURCE,
        "bean_agent": {
            "repo": "16deng/bean-agent",
            "planning_commit": "c3bb6c0e5e0f5ed3ec1505f0f8f1758e89f74b5a",
            "planning_tree": "fe3441fa2df38b30fbab47f02715a32c3d461801",
            "formal_runner_commit": None,
            "formal_runner_binary_sha256": None,
        },
        "design": {
            "seed": 20261212, "repeats": 2, "paired_blocks": 24,
            "arms": {
                "A": "native single agent",
                "B": "Bean serial, shared memory, independent review",
                "C": "Bean parallel, shared memory, independent review",
                "D": "C without shared memory",
                "E": "C without independent review",
            },
            "arm_counts": ALLOCATION,
            "ablation_tasks": ABLATIONS,
            "ablation_control": "same-block C",
            "reuse_within_case_only": True,
            "match_initial_materials_tools_and_stages": True,
        },
        "configuration": {
            "requested_orchestration": "Astra Fast",
            "benchmark_model_id": None, "model_version": None,
            "reasoning_effort": None, "harness_version": None,
            "arm_configs_sha256": None, "tools_policy_sha256": None,
            "usage_meter_verified": False,
        },
        "budget": {
            "scope": "one case across all agents, reviews, retries and stages",
            "comparison_mode": None, "tokens_per_case": None,
            "timeout_seconds_per_case": None, "cost_cap_per_case": None,
            "total_cost_cap": None, "currency": None,
        },
        "authorization": {
            "formal_execution": False, "max_project_model_requests": 0,
            "max_paid_api_calls": 0, "max_additional_paid_credits": 0,
            "max_additional_charges": 0, "max_automatic_model_reviews": 0,
        },
        "tasks": tasks,
        "case_ids_in_slot_order": cases,
    }
    return manifest, rows


def encoded(manifest):
    return (json.dumps(manifest, ensure_ascii=False, indent=2) + "\n").encode("utf-8")


def main():
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    opts = parser.add_mutually_exclusive_group()
    opts.add_argument("--emit", action="store_true", help="print canonical plan only")
    opts.add_argument("--case", metavar="ID", help="show one validated slot")
    opts.add_argument("--require-ready", action="store_true", help="exit 2 for a plan-only freeze")
    parser.add_argument("--tasks", type=Path, help="also check the evaluator's original tasks.jsonl")
    parser.add_argument("--baseline-bundle", type=Path, help="also hash the L1-01 baseline-only bundle")
    args = parser.parse_args()
    try:
        manifest, rows = build(ROOT, args.tasks)
        expected = encoded(manifest)
        if args.baseline_bundle is not None:
            if digest(read_file(args.baseline_bundle)) != CSV_BASE["bundle_sha256"]:
                raise ValueError("L1-01 baseline bundle SHA-256 mismatch")
        if args.emit:
            sys.stdout.buffer.write(expected)
            return 0
        if read_file(ROOT / "manifest.json") != expected:
            raise ValueError("manifest.json: frozen bytes differ")
        cases = manifest["case_ids_in_slot_order"]
        if args.case is not None:
            if args.case not in cases:
                raise ValueError("unknown case_id")
            row = rows[cases.index(args.case)]
            print(json.dumps({"case_id": args.case, **row,
                              "baseline": manifest["tasks"][row["task"]]["baseline"],
                              "formal_execution": False, "manifest_sha256": digest(expected)}))
            return 0
        if args.require_ready:
            print("BLOCKED planned-v1: no execution authorization, model/meter, budget, "
                  "formal runner, staged inputs or isolated judges, 11 baselines missing",
                  file=sys.stderr)
            return 2
        print("VALID tasks=12 repeats=2 blocks=24 A=24 B=24 C=24 D=12 E=12 "
              "planned=96 baselines=1/12 ready=false")
        print("task_bytes=" + ("verified" if args.tasks else "not-supplied"))
        print("manifest_sha256=" + digest(expected))
        return 0
    except (ValueError, OSError, KeyError) as exc:
        print(f"INVALID {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
