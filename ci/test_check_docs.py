import hashlib
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

from check_docs import check


class DocumentChecks(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        subprocess.run(["git", "init", "-q"], cwd=self.root, check=True)

    def track(self, name, text):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, encoding="utf-8")
        subprocess.run(["git", "add", "--", name], cwd=self.root, check=True)

    def test_relative_link_to_a_file_and_an_encoded_space(self):
        self.track("notes/a b.md", "text")
        self.track("README.md", "[notes](notes/a%20b.md#section)")
        self.assertEqual(check(self.root), (2, 1, 0, []))

    def test_missing_tracked_reference_fails_the_real_command(self):
        self.track("README.md", "intro\n[missing](lost.md)")
        result = subprocess.run(
            [sys.executable, str(Path(__file__).with_name("check_docs.py").resolve())],
            cwd=self.root, capture_output=True, text=True,
        )
        self.assertEqual(result.returncode, 1)
        self.assertIn("README.md:2: missing or non-local target lost.md", result.stderr)

    def test_code_examples_and_remote_urls_are_not_file_links(self):
        self.track("README.md", "`[x](no.md)`\n~~~text\n[x](no.md)\n~~~\n[x](https://example.org)")
        self.assertEqual(check(self.root), (1, 0, 0, []))

    def test_local_link_cannot_leave_repository(self):
        self.track("README.md", "[outside](../outside.md)")
        self.assertTrue(check(self.root)[-1])

    def test_untracked_file_does_not_make_a_publishable_link(self):
        (self.root / "local.txt").write_text("local only", encoding="utf-8")
        self.track("README.md", "[local](local.txt)")
        self.assertIn("missing or non-local", check(self.root)[-1][0])

    def test_json_requires_valid_syntax_and_a_closing_fence(self):
        for text, reason in [("```json\n{]\n```", "invalid JSON"), ("```json\n{}", "unclosed")]:
            with self.subTest(reason=reason):
                self.track("README.md", text)
                self.assertIn(reason, check(self.root)[-1][0])

    def test_json_digest_uses_exact_utf8_and_newlines(self):
        value = "三月\n"
        data = {"after": value, "after_sha256": hashlib.sha256(value.encode()).hexdigest()}
        for changed in (False, True):
            with self.subTest(changed=changed):
                if changed:
                    data["after"] = value.replace("\n", "\r\n")
                self.track("README.md", "~~~json\n" + json.dumps(data) + "\n~~~")
                count, _, samples, errors = check(self.root)
                self.assertEqual((count, samples, bool(errors)), (1, 1, changed))
