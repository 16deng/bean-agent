"""Check repository-local Markdown file links and fenced JSON examples."""

import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from urllib.parse import unquote, urlsplit


FENCE = re.compile(r"^ {0,3}(`{3,}|~{3,})(.*)$")
LINK = re.compile(r'!?\[[^\]\n]*\]\((<[^>\n]+>|(?:[^()\s]|\([^()\s]*\))+)(?:\s+"[^"]*")?\)')
INLINE_CODE = re.compile(r"(`+).*?\1")


def reject_nonfinite_number(token):
    raise ValueError(f"{token} is not a valid JSON number")


def strip_html_comments(line, in_comment):
    visible = []
    while True:
        if in_comment:
            _, end, line = line.partition("-->")
            if not end:
                return "".join(visible), True
            in_comment = False
        before, start, line = line.partition("<!--")
        visible.append(before)
        if not start:
            return "".join(visible), False
        in_comment = True


def check(root):
    root = Path(root).resolve()
    output = subprocess.check_output(["git", "ls-files", "-z"], cwd=root)
    tracked = {Path(os.fsdecode(part)) for part in output.split(b"\0") if part}
    targets = tracked | {parent for item in tracked for parent in item.parents}
    names = sorted(p.as_posix() for p in tracked if p.suffix == ".md")
    errors = []
    links = examples = 0
    for name in names:
        path = root / name
        if not path.resolve().is_relative_to(root):
            errors.append(f"{name}: source outside repository")
            continue
        try:
            lines = path.read_text(encoding="utf-8").splitlines()
        except (OSError, UnicodeError) as exc:
            errors.append(f"{name}: {exc}")
            continue
        fence = None
        previous_blank, indented, in_comment = True, False, False
        for n, line in enumerate(lines, 1):
            blank_before, previous_blank = previous_blank, not line.strip()
            match = FENCE.match(line)
            if fence:
                if match and match[1][0] == fence[0] and len(match[1]) >= len(fence) and not match[2].strip():
                    if is_json:
                        examples += 1
                        try:
                            obj = json.loads("\n".join(block), parse_constant=reject_nonfinite_number)
                            if isinstance(obj, dict) and "after_sha256" in obj:
                                if not isinstance(obj.get("after"), str) or hashlib.sha256(obj["after"].encode()).hexdigest() != obj["after_sha256"]:
                                    raise ValueError("after_sha256 does not match the UTF-8 bytes of after")
                        except ValueError as exc:
                            errors.append(f"{name}:{start}: invalid JSON example: {exc}")
                    fence = None
                elif is_json:
                    block.append(line)
                continue
            if not in_comment:
                if previous_blank:
                    continue
                if (blank_before or indented) and line.startswith(("    ", "\t")):
                    indented = True
                    continue
                indented = False
                if match:
                    fence, start = match[1], n
                    is_json = match[2].strip().lower() == "json"
                    block = []
                    continue
            visible, in_comment = strip_html_comments(INLINE_CODE.sub("", line), in_comment)
            for link in LINK.finditer(visible):
                raw = link[1].strip("<>")
                try:
                    url = urlsplit(raw)
                    if url.scheme or url.netloc or not url.path:
                        continue
                    links += 1
                    relative = unquote(url.path)
                    target = (path.parent / relative).resolve()
                    if (Path(relative).is_absolute() or not target.is_relative_to(root)
                            or target.relative_to(root) not in targets or not target.exists()):
                        errors.append(f"{name}:{n}: missing or non-local target {raw}")
                except (OSError, RuntimeError, ValueError) as exc:
                    errors.append(f"{name}:{n}: invalid link target: {exc}")
        if fence:
            errors.append(f"{name}:{start}: unclosed code fence")
    return len(names), links, examples, errors


if __name__ == "__main__":
    count, links, samples, errors = check(Path.cwd())
    print(f"Markdown files: {count}, local links: {links}, JSON examples: {samples}")
    for error in errors:
        print(error, file=sys.stderr)
    sys.exit(1 if errors else 0)
