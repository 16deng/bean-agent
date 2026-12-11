"""Verify isolated task discussions in a real terminal and Git workbench."""

import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile


terminal = runpy.run_path(str(Path(__file__).with_name("test-discussion-composer.py")))["terminal"]


def run(binary, root):
    env = {**os.environ, "HOME": str(root / "home"), "TERM": "xterm"}
    env.pop("OPENAI_API_KEY", None)
    env.pop("BEAN_WORKSPACE", None)
    Path(env["HOME"]).mkdir()
    repo = root / "repository-name-longer-than-the-forty-column-terminal"
    subprocess.run(["git", "init", "-q", repo], env=env, check=True)
    src = repo / "README.md"
    src.write_text("original tracked file\n")
    subprocess.run(["git", "-C", repo, "add", "."], env=env, check=True)
    subprocess.run(["git", "-C", repo, "-c", "user.name=Fixture", "-c",
                    "user.email=fixture@example.test", "commit", "-qm", "fixture"],
                   env=env, check=True)
    fixed_agent = root / "fixed-plan.py"
    fixed_agent.write_text(
        "import json, sys\n"
        "request = json.load(sys.stdin)\n"
        "assert request['role'] == 'planning'\n"
        "proposal = {'goal':request['discussion'][-1]['text'],'tickets':["
        "{'id':'fixture','title':'fixture task','brief':'scope','agent':'lead',"
        "'write':['README.md'],'checks':['unit']}]}\n"
        "print(json.dumps({'session':'fixed-plan', 'text':json.dumps(proposal)}))\n"
    )
    config = root / "config.json"
    config.write_text(json.dumps({
        "main": "lead", "reviewer": "lead", "context": ["README.md"],
        "checks": {"unit": {"argv": ["true"]}},
        "agents": {"lead": {"kind": "command", "command": sys.executable, "args": [str(fixed_agent)]}},
    }))
    home = root / "private-state"
    argv = [binary, "workspace", "--state", home]

    def bean(*args):
        result = subprocess.run([*argv, *args], env=env, cwd=repo, capture_output=True, timeout=10)
        assert result.returncode == 0, result.stderr
        return result.stdout

    bean("init", repo, config)
    first = json.loads(bean("plan", "First issue"))
    second = json.loads(bean("plan", "Second issue"))
    assert [first["number"], second["number"]] == [1, 2]
    bean("comment", "1", "-", "First discussion only")
    bean("comment", "2", "fixture", "Second discussion only")
    state_bytes = (home / "workspace.json").read_bytes()

    for columns in (40, 80):
        with terminal([*argv, "desk"], env, columns, repo) as (_, expect, send, leave):
            expect("Talk to lead")
            send(b"\t")
            expect("#2  draft")
            send(b"\r")
            expect("#2 Issue discussion")
            expect("Second issue")
            expect("Second discussion only", absent=("First discussion only",))
            expect("p Plan", absent=("First discussion only",))
            send(b"\x1b[B")
            expect("#2 Issue discussion")
            expect("Second discussion only", absent=("First discussion only", "Second issue"))
            expect("p Plan")
            send("p")
            expect("#2 Plan")
            expect("SHA256 " + second["digest"][:16], absent=(first["digest"][:16],))
            expect("q Discussion")
            send(b"\x1b[B")
            expect("#2 Plan")
            expect("q Discussion", absent=("SHA256 ", first["digest"][:16]))
            send("q")
            expect("#2 Issue discussion")
            expect("Second discussion only", absent=("Second issue",))
            send("q")
            expect("#2  draft")
            send(b"\x1b[B\x1b[B\r")
            expect("#1 Issue discussion")
            expect("First discussion only", absent=("Second discussion only",))
            expect("p Plan", absent=("Second discussion only",))
            send("p")
            expect("#1 Plan")
            expect("SHA256 " + first["digest"][:16], absent=(second["digest"][:16],))
            send("q")
            expect("First discussion only")
            send("m")
            expect("Talk to lead")
            leave()
        assert (home / "workspace.json").read_bytes() == state_bytes
    assert src.read_text() == "original tracked file\n"
    print(json.dumps({"terminal_columns": [40, 80], "issues": [2, 1], "plan_digests_match": True,
                      "issue_number_pinned_after_scroll": True, "read_only": True, "real_models": False}))


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="bean-issue-discussion-") as tmp:
        run(Path(sys.argv[1]).resolve(), Path(tmp))
