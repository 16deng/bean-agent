"""Run the pinned dispatch fixture on a local BeanAgent commit, without a worker."""

import argparse
import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile
import time
import uuid

from r01_eval import TEST, evaluate, fail

ROOT = Path(__file__).resolve().parents[1]
FIXTURE = "1a887d9231d2fc80f152f91d860552dbffb21c82"
PROBE = "cmd/bean/workflow_dispatch_baseline_test.go"
CLUSTER = "scripts/bench-rd02-dispatch.sh"
COMMAND = ["sh", CLUSTER, "go", "test", "-json", "-count=1", "-timeout=90s",
           "./cmd/bean", "-run", f"^{TEST}$"]


def git(*args):
    return subprocess.check_output(["git", "--no-replace-objects", "--no-lazy-fetch", *args],
                                   cwd=ROOT,
                                   stderr=subprocess.DEVNULL)


def measure(commit):
    # Never run against a developer's working tree, database or model profile.
    with tempfile.TemporaryDirectory(prefix="beanbench-") as temp:
        root = Path(temp)
        try:
            # git archive also accepts a bare tree, which has no commit provenance.
            if git("cat-file", "-t", commit).strip() != b"commit":
                return fail("not_a_commit")
            archive = git("archive", "--format=tar", commit)
            with tarfile.open(fileobj=io.BytesIO(archive)) as files:
                files.extractall(root, filter="data")
            for path in (CLUSTER, PROBE):
                data = git("show", f"{FIXTURE}:{path}")
                target = root / path
                if target.exists() and target.read_bytes() != data:
                    return fail("fixture_conflict")
                target.write_bytes(data)
        except subprocess.CalledProcessError:
            return fail("missing_git_object")
        env = {key: os.environ[key] for key in (
            "PATH", "PG_BIN", "GOMAXPROCS", "TMPDIR",
        ) if key in os.environ}
        # Preserve pre-warmed caches even when they normally depend on HOME.
        try:
            caches = subprocess.check_output(
                ["go", "env", "-json", "GOCACHE", "GOMODCACHE"], cwd=ROOT,
                env=dict(os.environ, GOTOOLCHAIN="local", GOWORK="off", GOPROXY="off"),
                stderr=subprocess.DEVNULL)
        except subprocess.CalledProcessError:
            return fail("go_setup")
        env.update(json.loads(caches), HOME=temp, GOWORK="off", GOPROXY="off", GOTOOLCHAIN="local")
        proc = subprocess.run(COMMAND, cwd=root, env=env, stdout=subprocess.PIPE,
                              stderr=subprocess.DEVNULL, encoding="utf-8", errors="replace")
        return evaluate(proc.stdout, proc.returncode)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="new JSONL file, never overwritten")
    parser.add_argument("--commit", help="full trusted local commit SHA (default HEAD)")
    args = parser.parse_args()
    runner = git("rev-parse", "HEAD").decode().strip()
    commit = runner if args.commit is None else args.commit
    if not re.fullmatch("[0-9a-f]{40}", commit):
        parser.error("expected a full 40-digit commit SHA")
    for name in ("run_r01.py", "r01_eval.py"):
        if (ROOT / "benchmarks" / name).read_bytes() != git("show", f"{runner}:benchmarks/{name}"):
            parser.error("commit runner changes before recording results")
    experiment = uuid.uuid4().hex
    trace = dict.fromkeys(("plan_revision issue_id run_id attempt_id agent_role harness "
                           "model_version reasoning_effort input_tokens cached_tokens output_tokens "
                           "cost queue_duration execution_duration review_duration context_duration").split())
    trace.update(benchmark_id="BeanBench-Reliability", experiment_id=experiment,
                 dataset_version=FIXTURE, task_id="R01", project_id="proj_dispatch_baseline",
                 trace_id=experiment + "/R01", git_commit=commit, final_git_commit=commit,
                 runner_commit=runner,
                 command=COMMAND, started_at_unix_ns=time.time_ns())
    try:
        output = args.output.open("x", encoding="utf-8")
    except OSError:
        parser.error("supply a new writable output filename")
    with output as sink:
        start = time.monotonic_ns()
        try:
            result = measure(commit)
        except (OSError, tarfile.TarError):
            result = fail("local_setup")
        trace.update(result, wall_ns=time.monotonic_ns() - start)
        print(json.dumps(trace, ensure_ascii=False), file=sink)
    rounds = sum(s["rounds"] for s in trace["samples"])
    receipts = sum(s["receipts"] for s in trace["samples"])
    print(f'R01 {trace["result"]} | {rounds} verified rounds | {receipts} receipts | '
          f'{trace["failure_reason"] or experiment}')
    return 0 if trace["result"] == "pass" else 1


if __name__ == "__main__":
    sys.exit(main())
