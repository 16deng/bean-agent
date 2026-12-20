import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]
RUNNER = ROOT / "ci" / "postgres_go.py"
DSN_ENV = "BEAN_TEST_DATABASE_URL"
TEST_DSN = "postgres://bean_test:fake-password@127.0.0.1:1/bean_test?sslmode=disable"

FAKE_GO = """
import json
from pathlib import Path
import sys

root = Path(__file__).resolve().parent
with (root / "calls.jsonl").open("a", encoding="utf-8") as calls:
    print(json.dumps(sys.argv[1:]), file=calls)
reply = json.loads((root / "reply.json").read_text(encoding="utf-8"))
print(reply["stdout"], end="", flush=True)
sys.stderr.write(reply["stderr"])
sys.exit(reply["status"])
"""


def _go_json(action):
    package = "github.com/16deng/bean-agent/cmd/bean-server"
    test = {"Package": package, "Test": "TestV2WorkflowPostgresSentinel"}
    records = [
        {"Action": "start", "Package": package},
        {"Action": "run", **test},
        {"Action": action, **test, "Elapsed": 0},
        # Go reports a package pass even if a particular test skipped.
        {"Action": "pass", "Package": package, "Elapsed": 0.01},
    ]
    return "".join(json.dumps(event) + "\n" for event in records)


@unittest.skipUnless(os.name == "posix", "requires POSIX executable scripts")
class PostgresGoProcessTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="postgres go-")
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.child_env = {
            "PATH": str(self.root),  # Never fall through to a real Go executable.
            "HOME": str(self.root),
            "TMPDIR": str(self.root),
            "PYTHONDONTWRITEBYTECODE": "1",
        }
        # Keep the interpreter's full path out of the shebang.
        python = self.root / "bean-fake-go-python"
        python.symlink_to(sys.executable)
        fake = self.root / "go"
        fake.write_text(
            f"#!/usr/bin/env {python.name}\n" + FAKE_GO, encoding="utf-8",
        )
        fake.chmod(0o700)

    def run_runner(self, *, action="pass", go_status=0, diagnostic="", with_dsn=True):
        reply = {"stdout": _go_json(action), "stderr": diagnostic, "status": go_status}
        (self.root / "reply.json").write_text(json.dumps(reply), encoding="utf-8")
        env = self.child_env.copy()
        if with_dsn:
            env[DSN_ENV] = TEST_DSN
        result = subprocess.run(
            [sys.executable, str(RUNNER)], cwd=ROOT, env=env,
            capture_output=True, text=True, timeout=15,
        )
        output = result.stdout + "\n" + result.stderr
        if TEST_DSN in output:
            self.fail("The runner exposed the synthetic test database URL")

        log = self.root / "calls.jsonl"
        calls = []
        if log.exists():
            calls = [json.loads(line) for line in log.read_text(encoding="utf-8").splitlines()]
        expected = [["test", "-json", "-count=1", "./..."]] if with_dsn else []
        self.assertEqual(calls, expected, output)
        return result.returncode, output

    def test_postgres_pass_succeeds(self):
        status, output = self.run_runner()
        self.assertEqual(status, 0, output)

    def test_skipped_only_is_rejected(self):
        status, output = self.run_runner(action="skip")
        self.assertNotEqual(status, 0, output)

    def test_go_failure_overrides_the_same_passing_events(self):
        diagnostic = "fake go: failure after the passing test"
        status, output = self.run_runner(go_status=7, diagnostic=diagnostic + "\n")
        self.assertEqual(status, 7, output)
        self.assertIn(diagnostic, output)

    def test_missing_test_dsn_is_rejected_before_go_runs(self):
        status, output = self.run_runner(with_dsn=False)
        self.assertNotEqual(status, 0, output)
