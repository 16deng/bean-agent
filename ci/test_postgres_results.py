import io
import json
import unittest

from postgres_go import check_events


def _line(action, **fields):
    return json.dumps({"Action": action, **fields}) + "\n"


class PostgresResults(unittest.TestCase):
    # These are the gate's public contract, independent of the checker implementation.
    package = "github.com/16deng/bean-agent/cmd/bean-server"
    sentinel = "TestV2WorkflowPostgresSentinel"

    def sentinel_line(self, action, **changes):
        fields = {"Package": self.package, "Test": self.sentinel, **changes}
        return _line(action, **fields)

    def assert_events(self, expected, *lines):
        output = io.StringIO()
        result = check_events(iter(lines), output)
        diagnostic = output.getvalue()
        self.assertIs(result, expected, diagnostic)
        if not expected:
            self.assertTrue(
                any(char.isalpha() for char in diagnostic),
                f"expected a readable diagnostic, got {diagnostic!r}",
            )

    def test_exact_sentinel_pass(self):
        self.assert_events(True, self.sentinel_line("pass"))

    def test_exact_skip_or_fail_overrides_pass(self):
        for action in ("skip", "fail"):
            with self.subTest(action=action):
                self.assert_events(
                    False, self.sentinel_line("pass"), self.sentinel_line(action)
                )

    def test_wrong_package(self):
        for package in (f"{self.package}/other", f"example.invalid/{self.package}"):
            with self.subTest(package=package):
                self.assert_events(False, self.sentinel_line("pass", Package=package))

    def test_subtest_only(self):
        self.assert_events(False, self.sentinel_line("pass", Test=f"{self.sentinel}/case"))

    def test_sentinel_absent(self):
        self.assert_events(False)
        self.assert_events(False, _line("pass", Package=self.package))
        self.assert_events(False, self.sentinel_line("pass", Test=f"{self.sentinel}Other"))

    def test_pass_text_in_output_is_not_a_pass_event(self):
        text = f"--- PASS: {self.sentinel} (0.00s)\n"
        self.assert_events(False, self.sentinel_line("output", Output=text))

    def test_invalid_records_are_rejected_even_after_pass(self):
        for record in ("{\n", "[]\n", "null\n", '"text"\n'):
            with self.subTest(record=record):
                self.assert_events(False, self.sentinel_line("pass"), record)

    def test_build_and_package_records_do_not_invalidate_pass(self):
        records = (
            _line("build-output", ImportPath=self.package, Output=f"# {self.package}\n"),
            _line("output", Package=self.package, Output="PASS\n"),
            _line("pass", Package=self.package, Elapsed=0.01),
        )
        for record in records:
            with self.subTest(record=record):
                self.assert_events(True, self.sentinel_line("pass"), record)

    def test_sequential_go_test_json_records(self):
        test = {"Test": self.sentinel}
        records = (
            ("start", {}),
            ("run", test),
            ("output", {**test, "Output": f"=== RUN   {self.sentinel}\n"}),
            ("output", {**test, "Output": f"--- PASS: {self.sentinel} (0.00s)\n"}),
            ("pass", {**test, "Elapsed": 0}),
            ("output", {"Output": "PASS\n"}),
            ("pass", {"Elapsed": 0.006}),
        )
        lines = (
            _line(
                action,
                Time=f"2025-01-02T03:04:05.{index:03d}Z",
                Package=self.package,
                **fields,
            )
            for index, (action, fields) in enumerate(records)
        )
        self.assert_events(True, *lines)
