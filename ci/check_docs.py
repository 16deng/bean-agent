"""Check Markdown file links and fenced JSON examples in the tracked repository."""

import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
from urllib.parse import unquote, urlsplit

from markdown_it import MarkdownIt


def reject_nonfinite_number(token):
    raise ValueError(f"{token} is not a valid JSON number")


def check_json(content):
    obj = json.loads(content, parse_constant=reject_nonfinite_number)
    if isinstance(obj, dict) and "after_sha256" in obj:
        after = obj.get("after")
        if not isinstance(after, str) or hashlib.sha256(after.encode()).hexdigest() != obj["after_sha256"]:
            raise ValueError("after_sha256 does not match the UTF-8 bytes of after")


def link_targets(token, line):
    for child in token.children or ():
        if child.type == "link_open":
            yield line, child.attrGet("href")
        elif child.type == "image":
            yield line, child.attrGet("src")
        if child.type in ("softbreak", "hardbreak"):
            line += 1
        else:
            line += child.content.count("\n")


def check(root):
    root = Path(root).resolve()
    output = subprocess.check_output(["git", "ls-files", "-z"], cwd=root)
    tracked = {Path(os.fsdecode(part)) for part in output.split(b"\0") if part}
    targets = tracked | {parent for item in tracked for parent in item.parents}
    names = sorted(p.as_posix() for p in tracked if p.suffix == ".md")
    parser = MarkdownIt("commonmark").enable("table")
    errors = []
    links = examples = 0
    for name in names:
        path = root / name
        if not path.resolve().is_relative_to(root):
            errors.append(f"{name}: source outside repository")
            continue
        try:
            document = path.read_text(encoding="utf-8")
        except (OSError, UnicodeError) as exc:
            errors.append(f"{name}: {exc}")
            continue
        line = 1
        for token in parser.parse(document):
            if token.map is not None:
                line = token.map[0] + 1
            if token.type == "fence":
                # CommonMark also emits a fence when a container ends without a closing marker.
                body_lines = token.content.count("\n") + bool(token.content and not token.content.endswith("\n"))
                if token.map[1] - token.map[0] != body_lines + 2:
                    errors.append(f"{name}:{line}: unclosed code fence")
                elif token.info.strip().lower() == "json":
                    examples += 1
                    try:
                        check_json(token.content)
                    except ValueError as exc:
                        errors.append(f"{name}:{line}: invalid JSON example: {exc}")
            elif token.type == "inline":
                for location, raw in link_targets(token, line):
                    try:
                        url = urlsplit(raw)
                        if url.scheme or url.netloc or not url.path:
                            continue
                        links += 1
                        relative = unquote(url.path)
                        target = (path.parent / relative).resolve()
                        if (Path(relative).is_absolute() or not target.is_relative_to(root)
                                or target.relative_to(root) not in targets or not target.exists()):
                            errors.append(f"{name}:{location}: missing or non-local target {raw}")
                    except (OSError, RuntimeError, ValueError) as exc:
                        errors.append(f"{name}:{location}: invalid link target: {exc}")
    return len(names), links, examples, errors


if __name__ == "__main__":
    count, links, samples, errors = check(Path.cwd())
    print(f"Markdown files: {count}, local links: {links}, JSON examples: {samples}")
    for error in errors:
        print(error, file=sys.stderr)
    sys.exit(1 if errors else 0)
