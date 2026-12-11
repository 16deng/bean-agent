"""Exercise approved work across a real terminal exit and hangup."""

from contextlib import ExitStack
import fcntl
import json
import os
from pathlib import Path
import runpy
import signal
import subprocess
import sys
import tempfile
import time


def wait_until(probe, description):
    deadline = time.monotonic() + 15
    while time.monotonic() < deadline:
        if value := probe():
            return value
        time.sleep(0.025)
    raise AssertionError(description)


def adapter(root):
    request = json.load(sys.stdin)
    role = request["role"]
    ids = ("alpha", "beta", "dependent")
    if role == "planning":
        answer = {"goal": "Test detached delivery", "tickets": [
            {"id": name, "title": name, "brief": "Create the approved file", "agent": "lead",
             "write": [name + ".txt"], "checks": ["contents"],
             **({"depends": ["alpha", "beta"], "read": ["alpha.txt", "beta.txt"]} if name == "dependent" else {})}
            for name in ids
        ]}
    elif role == "development":
        name = request["ticket"]["id"]
        assert request["attempt"] == 1
        with (root / (name + ".started")).open("x") as marker:
            json.dump({"runner": os.getppid(), "session": os.getsid(0)}, marker)
        if name == "dependent":
            assert request["files"] == {"alpha.txt": "alpha\n", "beta.txt": "beta\n"}
        else:
            wait_until(lambda: (root / "release").exists(), "waited for disconnected owner")
        answer = {"changes": [{"path": name + ".txt", "content": name + "\n"}]}
    elif role == "review":
        assert request["candidate_digest"] and request["tests"] and request["patch"]
        answer = {"verdict": "approve", "reason": "Reviewed the fixture and its checks"}
    elif role == "summary":
        answer = "Reviewed the three approved changes"
    else:
        raise AssertionError(role)
    print(json.dumps({"session": f"{role}-{os.getpid()}",
                      "text": answer if isinstance(answer, str) else json.dumps(answer)}))


def exercise(binary, sandbox, root, crash):
    terminal = runpy.run_path(str(Path(__file__).with_name("test-discussion-composer.py")))["terminal"]
    env = {**os.environ, "HOME": str(root), "TERM": "xterm"}
    env.pop("BEAN_WORKSPACE", None)
    repo = root / "project"
    subprocess.run(["git", "init", "-q", repo], check=True, env=env)
    (repo / ".git" / "fixture-bwrap").symlink_to(sandbox)
    # The dependent ticket pins committed versions; its request then receives the reviewed updates.
    for name in ("alpha.txt", "beta.txt"):
        (repo / name).write_text("initial\n")
    subprocess.run(["git", "-C", repo, "add", "."], check=True, env=env)
    subprocess.run(["git", "-C", repo, "-c", "user.name=Fixture", "-c",
                    "user.email=fixture@example.test", "commit", "-qm", "fixture"], check=True, env=env)
    cfg = root / "config.json"
    profile = {"kind": "command", "command": sys.executable, "args": [str(Path(__file__).resolve()), "--fixture", str(root)]}
    cfg.write_text(json.dumps({"main": "lead", "reviewer": "lead", "parallelism": 2,
                               "sandbox": "./.git/fixture-bwrap", "agents": {"lead": profile},
                               "checks": {"contents": {"argv": ["/bin/sh", "-c",
                                   "test -s alpha.txt && test -s beta.txt"]}}}))

    def bean(*args):
        return subprocess.check_output([binary, "workspace", *args], env=env, cwd=repo, text=True, timeout=15)

    state = Path(json.loads(bean("init", ".", cfg))["workspace"]) / "workspace.json"
    plan = json.loads(bean("plan", "Prepare a fixture plan"))

    def issue():
        return json.loads(state.read_text())["issues"][0]

    runner = None
    try:
        with ExitStack() as clients:
            first = clients.enter_context(terminal([binary], env, 80, repo, controlling=True))
            second = clients.enter_context(terminal([binary], env, 40, repo, controlling=True))
            first[2]("/approve " + plan["digest"] + "\r")
            alpha, beta = [root / (name + ".started") for name in ("alpha", "beta")]
            wait_until(lambda: alpha.exists() and alpha.stat().st_size and beta.exists() and beta.stat().st_size,
                       "two approved adapters did not start")
            owner = json.loads(alpha.read_text())
            assert owner == json.loads(beta.read_text())
            candidate = owner["runner"]
            frontends = (os.getsid(first[0].pid), os.getsid(second[0].pid))
            assert candidate == owner["session"] and candidate not in frontends, (owner, frontends)
            runner = candidate
            assert issue()["runs"]["dependent"]["status"] == "queued"
            assert not (root / "dependent.started").exists()
            first[3]()
            os.kill(second[0].pid, signal.SIGHUP)
            assert second[0].wait(timeout=6) == -signal.SIGHUP

        os.kill(runner, 0)
        if crash:
            os.killpg(runner, signal.SIGKILL)
            runner = None
        else:
            (root / "release").touch()
            result = wait_until(lambda: (i := issue())["phase"] == "awaiting_acceptance" and i,
                                "did not record the reviewed delivery with both clients closed")
            assert not result.get("accepted") and result["final"]
            assert all(run["status"] == "ready" and len(run["attempts"]) == 1
                       for run in result["runs"].values())
            assert json.loads((root / "dependent.started").read_text())["runner"] == runner
            delivery = json.loads(bean("receipt", "1"))
            assert len(delivery["changes"]) == 3 and all(test["exit"] == 0 for test in delivery["tests"])
            assert (repo / "alpha.txt").read_text() == "initial\n"

        with terminal([binary], env, 80, repo, controlling=True) as reopened:
            if crash:
                def recovered():
                    runs = issue()["runs"]
                    return all(runs[name]["status"] == "needs_check" for name in ("alpha", "beta"))
                wait_until(recovered, "lost adapters were not marked for checking")
                assert issue()["runs"]["dependent"]["status"] == "queued"
                assert not (root / "dependent.started").exists()
                assert all(len(issue()["runs"][name]["attempts"]) == 1 for name in ("alpha", "beta"))
            reopened[3]()
    finally:
        if runner is not None:
            # A successful finite runner should release its lock and exit on its own.
            with (state.parent / "runner.lock").open("rb") as lock:
                def unlocked():
                    try:
                        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                        return True
                    except BlockingIOError:
                        return False
                try:
                    wait_until(unlocked, "runner retained the lock after settling")
                except AssertionError:
                    os.killpg(runner, signal.SIGKILL)
                    raise
    print(json.dumps({"runner_lost": crash, "parallel_attempts": 2, "client_exit": True,
                      "last_client_hangup": True, "dependent_started": not crash, "real_model": False}))


if __name__ == "__main__":
    if sys.argv[1] == "--fixture":
        adapter(Path(sys.argv[2]))
    else:
        for crash in (False, True):
            with tempfile.TemporaryDirectory(prefix="bean-background-") as tmp:
                exercise(Path(sys.argv[1]).resolve(), Path(sys.argv[2]).resolve(), Path(tmp), crash)
