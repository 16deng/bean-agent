"""Offline CLI contract and frozen-input rejection tests."""
import hashlib
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent


class FrozenPlan(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        for name in ("schedule.jsonl", "validate.py", "manifest.json"):
            shutil.copyfile(ROOT / name, self.root / name)

    def cli(self, *args, status=0):
        result = subprocess.run([sys.executable, "-I", "-B", "-S", self.root / "validate.py", *args],
                                capture_output=True, timeout=10)
        self.assertEqual(result.returncode, status, result.stderr)
        if status:
            self.assertFalse(result.stdout)
            self.assertIn(b"BLOCKED" if status == 2 else b"INVALID", result.stderr)
        return result.stdout

    def test_reproducible_plan(self):
        summary = self.cli()
        self.assertIn(b"planned=96 baselines=1/12 ready=false", summary)
        self.assertIn(b"task_bytes=not-supplied", summary)
        data = self.cli("--emit")
        self.assertEqual(data, (self.root / "manifest.json").read_bytes())
        self.assertEqual(hashlib.sha256(data).hexdigest(),
                         "948616065e35006a88689f2a480e1d1ca8f58671dac8aadd99a3e37d977ee301")
        ids = json.loads(data)["case_ids_in_slot_order"]
        self.assertEqual(len(set(ids)), 96)
        self.assertEqual(ids[0], "L1-03-r1-A")
        self.assertEqual(ids[13:16], ["L1-01-r1-C", "L1-01-r1-B", "L1-01-r1-A"])
        self.assertEqual(ids[87:90], ["L1-01-r2-B", "L1-01-r2-A", "L1-01-r2-C"])

    def test_seeded_order(self):
        def ordered(scope, items):
            return sorted(items, key=lambda item: hashlib.sha256(
                f"20261212/{scope}/{item}".encode()).digest())

        plan = json.loads((self.root / "manifest.json").read_bytes())
        ids = []
        for repeat in (1, 2):
            for task in ordered(repeat, plan["tasks"]):
                block = f"{task}-r{repeat}"
                arms = "ABCDE" if task in plan["design"]["ablation_tasks"] else "ABC"
                ids.extend(f"{block}-{arm}" for arm in ordered(block, arms))
        self.assertEqual(ids, plan["case_ids_in_slot_order"])

    def test_lookup_and_readiness(self):
        csv = json.loads(self.cli("--case", "L1-01-r1-C"))
        self.assertEqual((csv["slot"], csv["state"]), (14, "planned"))
        self.assertFalse(csv["formal_execution"])
        self.assertEqual(csv["baseline"]["commit"], "383adfb5d171ffb35ecaab6b9f956385785edec1")
        self.assertIsNone(json.loads(self.cli("--case", "L1-03-r1-A"))["baseline"])
        self.cli("--case", "L1-01-r1-D", status=1)
        self.cli("--require-ready", status=2)

    def test_reject_data_drift(self):
        schedule = self.root / "schedule.jsonl"
        original = schedule.read_bytes()
        schedule.write_bytes(original.replace(b"\n", b"\r\n"))
        self.cli(status=1)
        lines = original.splitlines(keepends=True)
        schedule.write_bytes(b"".join([lines[1], lines[0], *lines[2:]]))
        self.cli(status=1)
        schedule.write_bytes(b"".join([lines[0], lines[0], *lines[2:]]))
        self.cli(status=1)
        schedule.unlink()
        self.cli(status=1)

    def test_reject_unapproved_or_changed_manifest(self):
        path = self.root / "manifest.json"
        original = path.read_text("utf-8")
        for before, after in [
            ("L1-03-r1-A", "L1-03-r1-E"), ("383adfb5", "00000000"),
            ('"formal_execution": false', '"formal_execution": true'),
            ('"max_project_model_requests": 0', '"max_project_model_requests": 1'),
            ('"benchmark_model_id": null', '"benchmark_model_id": "unverified"'),
            ('"repeats": 2', '"repeats": 1'), ("{", '{"score": 1,'),
        ]:
            with self.subTest(field=before):
                self.assertIn(before, original)
                path.write_text(original.replace(before, after, 1), encoding="utf-8")
                self.cli(status=1)

    def test_do_not_accept_any_bundle_or_link(self):
        task = self.root / "schedule.jsonl"
        self.cli("--tasks", task, status=1)
        self.cli("--baseline-bundle", task, status=1)
        copy = task.rename(self.root / "copy")
        task.symlink_to(copy)
        self.cli(status=1)


if __name__ == "__main__":
    unittest.main()
