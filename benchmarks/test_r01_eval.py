import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock

import run_r01
from r01_eval import evaluate

TEST = "TestRD02DispatchReplayBaseline"
ENV = "go1.27.5 linux/amd64 cpu_count=5 gomaxprocs=3 postgres=17.12"


def event(action, **fields):
    return json.dumps(dict(Action=action, Package="github.com/16deng/bean-agent/cmd/bean", **fields)) + "\n"


def sample(n):
    return event("output", Test=f"{TEST}/clients_{n}", Output=(
        f"    workflow_dispatch_baseline_test.go:109: dispatch replay: clients={n} "
        f"rounds=6 receipts={6 * n} request_p50=950µs request_p95=2ms "
        f"request_max={n + 1}ms burst_max={n + 2}ms queued_per_round=1\n"))


def trace():
    log = event("start") + event("run", Test=TEST)
    log += event("output", Test=TEST, Output="private fixture log\n")
    log += event("output", Test=TEST, Output=(
        f"    workflow_dispatch_baseline_test.go:46: local fixture: {ENV} (private build)\n"))
    for n in (1, 8, 32):
        test = f"{TEST}/clients_{n}"
        log += event("run", Test=test) + sample(n) + event("pass", Test=test)
    return log + event("pass", Test=TEST) + event("pass")


class ReplayEvidence(unittest.TestCase):
    def test_tree_is_not_a_commit(self):
        tree = run_r01.git("rev-parse", "HEAD^{tree}").decode().strip()
        self.assertEqual(run_r01.measure(tree)["failure_reason"], "not_a_commit")

    def test_missing_blob_stays_missing(self):
        # A local promisor can supply a missing file. Reading it must still fail offline.
        with tempfile.TemporaryDirectory() as d:
            origin, clone = Path(d) / "origin", Path(d) / "clone"
            subprocess.run(["git", "init", "-q", origin], check=True)
            (origin / "sample").write_text("fixture", encoding="utf-8")
            subprocess.run(["git", "add", "sample"], cwd=origin, check=True)
            subprocess.run(["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test",
                            "commit", "-qm", "fixture"], cwd=origin, check=True)
            subprocess.run(["git", "config", "uploadpack.allowFilter", "true"], cwd=origin, check=True)
            subprocess.run(["git", "clone", "-q", "--no-checkout", "--filter=blob:none",
                            origin.resolve().as_uri(), clone], check=True)
            with mock.patch.object(run_r01, "ROOT", clone):
                with self.assertRaises(subprocess.CalledProcessError):
                    run_r01.git("show", "HEAD:sample")
                self.assertIn(b"?", run_r01.git("rev-list", "--objects", "--missing=print", "HEAD"))

    def test_only_expected_fields(self):
        samples = [
            dict(clients=n, rounds=6, receipts=6 * n, queued_per_round=1, request_p50="950µs",
                 request_p95="2ms", request_max=f"{n + 1}ms", burst_max=f"{n + 2}ms")
            for n in (1, 8, 32)
        ]
        expected = dict(result="pass", failure_reason=None, environment=ENV, samples=samples)
        self.assertEqual(evaluate(trace(), 0), expected)

    def test_incomplete_or_inconsistent_evidence(self):
        log, row, parent = trace(), sample(8), event("pass", Test=TEST)
        for label, reason, code, events in (
            ("missing", "invalid_events", 0, log.replace(row, "")),
            ("duplicate", "invalid_events", 0, log.replace(row, row * 2)),
            ("group", "invalid_events", 0, log.replace(row, row.replace("clients_8", "clients_1"))),
            ("parent", "invalid_events", 0, log.replace(parent, parent * 2)),
            ("package", "invalid_events", 0, log.replace("cmd/bean", "cmd/other")),
            ("truncated", "invalid_events", 0, log.removesuffix(event("pass"))),
            ("malformed", "invalid_events", 0, log + "{private fixture log"),
            ("nan", "invalid_events", 0, '{"Elapsed":NaN,' + log[1:]),
            ("receipts", "invalid_evidence", 0, log.replace("receipts=48", "receipts=47")),
            ("rounds", "invalid_evidence", 0, log.replace("rounds=6", "rounds=5")),
            ("queue", "invalid_evidence", 0, log.replace("queued_per_round=1", "queued_per_round=2")),
            ("nearest rank", "invalid_evidence", 0, log.replace("request_max=2ms", "request_max=3ms")),
            ("duration", "invalid_evidence", 0, log.replace("p95=2ms", "p95=private")),
            ("environment", "invalid_evidence", 0, log.replace(ENV, "private fixture log")),
            ("skip", "skipped", 0, log.replace(parent, event("skip", Test=TEST))),
            ("fail", "test_failed", 0, log.replace(parent, event("fail", Test=TEST))),
            ("timeout", "timeout", None, log),
            ("exit", "nonzero_exit", 1, log),
        ):
            with self.subTest(label=label):
                expected = dict(result="fail", failure_reason=reason, samples=[], environment=None)
                self.assertEqual(evaluate(events, code), expected)
