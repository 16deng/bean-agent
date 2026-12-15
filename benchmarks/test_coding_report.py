"""Offline registration checks. No model, service or worker."""
import copy
from hashlib import sha256
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

import coding_report as c


class CodingReport(unittest.TestCase):
    def setUp(self):
        sample = Path(__file__).with_name("coding_examples.jsonl")
        self.rows = list(c.read_rows(sample.read_bytes()))
        self.plan = {row["slot"]: dict(row) for row in self.rows}

    def test_fixed_denominators_and_offline_cost(self):
        real = c.report(self.plan, [], "real_model")
        self.assertEqual([s["planned"] for s in real["arms"].values()], [24, 24, 24, 12, 12])
        self.assertEqual(real["total"]["not_run"], 96)
        self.assertIsNone(real["total"]["success_rate"])
        ex = c.report(self.plan, self.rows, "offline_example")
        self.assertEqual([ex["total"][key] for key in (
            "executed", "succeeded", "failed", "unscorable", "not_run",
            "assisted_passes", "interventions")], [3, 1, 1, 1, 93, 1, 1])
        self.assertIsNone(ex["total"]["cost_usd_micros"])
        self.assertEqual([ex["slots"][14][key] for key in (
            *c.USAGE, "wall_ns")], [100, 20, 15, 6, 1_000_000_000])
        self.assertIsNone(ex["total"]["success_rate"])

    def test_reject_mislabelled_or_duplicate(self):
        with self.assertRaises(ValueError):
            c.report(self.plan, self.rows, "real_model")
        with self.assertRaises(ValueError):
            c.schedule(b"[]\n")
        with self.assertRaises(ValueError):
            list(c.read_rows(b'{"slot":14,"slot":15}'))
        for change in (dict(arm="B"), dict(slot=True), dict(slot=97),
                       dict(block="L1-01-r2"), dict(task_sha256="e"*64),
                       dict(calls=[]), dict(grade_sha256=None),
                       dict(entrypoint="native"), dict(wall_ns=-1)):
            with self.subTest(change=change), self.assertRaises(ValueError):
                c.report(self.plan, [self.rows[0] | change], "offline_example")
        with self.assertRaises(ValueError):
            c.report(self.plan, self.rows * 2, "offline_example")
        self.rows[1]["calls"] = self.rows[0]["calls"]
        with self.assertRaises(ValueError):
            c.report(self.plan, self.rows, "offline_example")

    def test_unknowns(self):
        row = self.rows[0]
        for change in (dict(interventions=None), dict(grade=None, grade_sha256=None)):
            result = c.report(self.plan, [row | change], "offline_example")
            self.assertEqual(result["total"]["unscorable"], 1)
        for usage in (dict(cached_tokens=71), dict(input_tokens=True),
                      dict(cost_usd_micros=-1), dict(output_tokens=0.1)):
            other = copy.deepcopy(row)
            other["calls"][0].update(usage)
            with self.assertRaises(ValueError):
                c.report(self.plan, [other], "offline_example")

    def test_synthetic_sources_only(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)

            def store(obj):
                data = json.dumps(obj).encode()
                key = sha256(data).hexdigest()
                (root / key).write_bytes(data)
                return key

            row = self.rows[0]
            row["kind"] = "real_model"
            protocol = dict(configuration=dict(usage_meter_verified=True, model_version="test",
                                               reasoning_effort="test"),
                            authorization=dict(formal_execution=False),
                            source_sha256={"schedule.jsonl": c.SCHEDULE},
                            bean_agent=dict(formal_runner_commit=row["runner_commit"]))
            for call in row["calls"]:
                call["receipt_sha256"] = store({"test": call["agent"]})
            row["grade_sha256"] = store({"test": "grade"})
            for enabled in (False, True):
                protocol["authorization"]["formal_execution"] = enabled
                row["protocol_sha256"] = store(protocol)
                trace = store({k: v for k, v in row.items() if k != "trace_sha256"})
                row["trace_sha256"] = trace
                if not enabled:
                    with self.assertRaises(ValueError):
                        c.report(self.plan, [row], "real_model", root)
            report = c.report(self.plan, [row], "real_model", root)
            self.assertEqual(report["total"]["succeeded"], 1)
            with self.assertRaises(ValueError):
                c.report(self.plan, [row | dict(grade="fail")], "real_model", root)
            (root / trace).write_bytes(b"changed")
            with self.assertRaises(ValueError):
                c.report(self.plan, [row], "real_model", root)
