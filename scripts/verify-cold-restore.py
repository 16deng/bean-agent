"""Reopen a signed synthetic BeanAgent project after restoring a cold database."""
import argparse
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import secrets
import select
import shutil
import socket
import subprocess
import sys
import tempfile
from urllib.parse import parse_qs, urlsplit

WRAP = Path(__file__).with_name("test-postgres.sh").resolve()
REPORT = Path("reports/monthly.md")
DELIVERY = Path("bean-deliveries/run-1") / REPORT
NOTE = "仅选入的合成账本规则。\n".encode()
SOURCE = b"# Local\n\nkeep\n"


def check(ok, description):
    if not ok:
        raise RuntimeError(description)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def pg_tool(name):
    override = os.environ.get(name.upper())
    candidates = [override, str(Path(os.environ.get("PG_BIN", "")) / name), shutil.which(name)]
    for candidate in candidates:
        if candidate and Path(candidate).is_file() and os.access(candidate, os.X_OK):
            return candidate
    raise RuntimeError(f"{name} is required (set {name.upper()} or PG_BIN)")


@contextmanager
def service(binary, project, dsn):
    with socket.socket() as port:
        port.bind(("127.0.0.1", 0))
        addr = "127.0.0.1:" + str(port.getsockname()[1])
    env = {"PATH": os.environ["PATH"], "BEAN_ADDR": addr, "BEAN_DATABASE_URL": dsn,
           "BEAN_PROJECT_ROOT": str(project)}
    keys = {r: os.environ["BEAN_RECOVERY_" + r.upper()] for r in ("owner", "main", "worker")}
    env.update({"BEAN_" + role.upper() + "_TOKEN": key for role, key in keys.items()})
    server = subprocess.Popen([binary, "serve"], env=env, stderr=subprocess.PIPE, stdout=subprocess.DEVNULL)
    try:
        readable, _, _ = select.select([server.stderr], [], [], 15)
        check(readable and b"BeanAgent listening" in server.stderr.readline(), "cannot start fixture")
        def call(role, *args, data=None, raw=False):
            client = {"PATH": env["PATH"], "BEAN_ADDR": addr, "BEAN_TOKEN": keys[role]}
            result = subprocess.run([binary, *args], input=data, env=client, capture_output=True,
                                    check=True, timeout=30)
            return result.stdout if raw else json.loads(result.stdout)
        yield call
    finally:
        if server.poll() is None:
            server.terminate()
        try:
            server.wait(timeout=8)
        except subprocess.TimeoutExpired:
            server.kill()
            server.wait()
        server.stderr.close()


def dump_schema(dsn):
    result = subprocess.run([pg_tool("pg_dump"), "--schema-only", "--no-owner", "--no-privileges",
                             "--dbname", dsn], capture_output=True, check=True, timeout=45)
    # Supported pg_dump versions can generate a fresh psql restriction key per dump.
    excluded = (b"\\restrict ", b"\\unrestrict ")
    return [line for line in result.stdout.splitlines() if not line.startswith(excluded)]


def stage_selected(box, project, saved):
    files = []
    for rel, name, expected, mode in ((REPORT, "input", saved["input"], saved["input_mode"]),
                                      (DELIVERY, "signed", saved["signed"], saved["signed_mode"])):
        dest = project / rel
        check(not os.path.lexists(dest), "refusing to overwrite a project file")
        body = (box / name).read_bytes()
        check(digest(body) == expected, "backup bytes differ")
        files.append((dest, body, mode))
    return files


def cleanup_created(created):
    for path in reversed(created):
        try:
            path.unlink()
        except FileNotFoundError:
            pass


def write_selected(files):
    created = []
    try:
        for dest, body, mode in files:
            fd = os.open(dest, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            created.append(dest)
            try:
                with os.fdopen(fd, "wb", closefd=False) as target:
                    target.write(body)
                    target.flush()
                os.fchmod(fd, mode)
            finally:
                os.close(fd)
    except Exception:
        cleanup_created(created)
        raise
    return created


def restore_selected(box, project, saved, dsn, archive):
    files = stage_selected(box, project, saved)
    created = write_selected(files)
    try:
        subprocess.run([pg_tool("pg_restore"), "--single-transaction", "--exit-on-error", "--no-owner",
                        "--no-privileges", "--dbname", dsn, archive], check=True, capture_output=True, timeout=45)
    except Exception:
        cleanup_created(created)
        raise


def reject_restore(box, project, saved, dsn, archive, expected):
    try:
        restore_selected(box, project, saved, dsn, archive)
    except RuntimeError as error:
        if str(error) == expected:
            return
        raise
    raise RuntimeError("unsafe restore succeeded")


def assert_fresh(dsn, baseline, description):
    check(dump_schema(dsn) == baseline, description)


def phase(binary, box, step):
    marker = (box / "fixture-id").read_text()
    check(secrets.compare_digest(marker, os.environ.get("BEAN_RECOVERY_ID", "")), "invalid fixture")
    project, archive = box / "project", box / "cold.dump"
    dsn = os.environ["BEAN_TEST_DATABASE_URL"]
    parsed = urlsplit(dsn)
    sockdir = Path(parse_qs(parsed.query)["host"][0])
    check(parsed.username == "bean_fixture" and parsed.path == "/postgres"
          and sockdir.name == "sock" and sockdir.parent.name.startswith("bean-test-pg."),
          "expected a private database from test-postgres.sh")
    if step == "source":
        with service(binary, project, dsn) as call:
            plan = call("main", "draft", "Revised", "main", "version")
            call("owner", "approve", "1", plan["sha256"])
            call("main", "delegate", "1", plan["sha256"])
            result = call("worker", "fixture-worker", "1")
            signed = call("main", "accept", "1", result["candidate_sha256"])
            source = call("owner", "knowledge", "save", "rule", "0", data=NOTE)
            pinned = call("owner", "draft-code", "main", "--knowledge-version", "rule", "1", source["sha256"])
            call("owner", "approve", "2", pinned["sha256"])
            updated = call("owner", "knowledge", "save", "rule", "1", data=NOTE + b"\nUpdated.\n")
        os.chmod(project / REPORT, 0o640)
        os.chmod(project / DELIVERY, 0o600)
        subprocess.run([pg_tool("pg_dump"), "--format=custom", "--no-owner", "--no-privileges",
                        "--file", archive, "--dbname", dsn], check=True, timeout=45)
        check(signed["actual_path"] == str(DELIVERY), "unexpected signed path")
        for rel, name in ((REPORT, "input"), (DELIVERY, "signed")):
            shutil.copyfile(project / rel, box / name)
        (box / "receipts.json").write_text(json.dumps({
            "source_cluster": str(sockdir.parent), "plan": plan["sha256"], "pin": pinned["sha256"],
            "signed": signed["accepted_sha256"], "input": digest(SOURCE), "note_versions": [updated, source],
            "input_mode": os.stat(project / REPORT).st_mode & 0o777,
            "signed_mode": os.stat(project / DELIVERY).st_mode & 0o777,
            "root_id": [project.stat().st_dev, project.stat().st_ino]}))
        return

    saved = json.loads((box / "receipts.json").read_text())
    check(str(sockdir.parent) != saved["source_cluster"] and not Path(saved["source_cluster"]).exists(),
          "source test cluster must have stopped and been removed")
    check([project.stat().st_dev, project.stat().st_ino] == saved["root_id"], "bound root changed")
    baseline = dump_schema(dsn)
    check(not any(b"CREATE TABLE" in line for line in baseline), "expected a fresh database")
    damaged_archive = box / "cold-damaged.dump"
    damaged_archive.write_bytes(archive.read_bytes()[:64])
    try:
        restore_selected(box, project, saved, dsn, damaged_archive)
    except subprocess.CalledProcessError:
        pass
    else:
        raise RuntimeError("damaged database archive unexpectedly restored")
    check(not (project / REPORT).exists() and not (project / DELIVERY).exists(), "database failure leaked files")
    assert_fresh(dsn, baseline, "database changed after damaged archive refusal")
    # A bad second backup must not leave the first file restored by itself.
    signed_path = box / "signed"
    genuine = signed_path.read_bytes()
    signed_path.write_bytes(b"damaged synthetic copy")
    reject_restore(box, project, saved, dsn, archive, "backup bytes differ")
    check(not (project / REPORT).exists() and not (project / DELIVERY).exists(), "partial restore")
    assert_fresh(dsn, baseline, "database changed after damaged copy refusal")
    signed_path.write_bytes(genuine)
    (project / REPORT).write_bytes(b"new manual edit")
    reject_restore(box, project, saved, dsn, archive, "refusing to overwrite a project file")
    check((project / REPORT).read_bytes() == b"new manual edit" and not (project / DELIVERY).exists(),
          "manual edit did not survive refusal")
    assert_fresh(dsn, baseline, "database changed after overwrite refusal")
    (project / REPORT).unlink()
    assert_fresh(dsn, baseline, "database not fresh before successful restore")
    restore_selected(box, project, saved, dsn, archive)
    with service(binary, project, dsn) as call:
        a, b = call("owner", "show", "1"), call("owner", "show", "2")
        delivery = call("main", "delivery", "1")
        opened = call("main", "open", "1", raw=True)
        check(a["sha256"] == saved["plan"] and a["approved_by"] == "owner", "lost first approval")
        check(b["sha256"] == saved["pin"] and b["approved_by"] == "owner" and b["active"]
              and b["knowledge_text"].encode() == NOTE and b["spec"]["knowledge_sha256"] == digest(NOTE),
              "lost selected knowledge")
        history = call("owner", "knowledge", "history", "rule")
        check(history["versions"] == saved["note_versions"] and b["knowledge_source"] == history["versions"][1],
              "restored knowledge source or version history differs")
        for receipt, original in zip(history["versions"], [NOTE + b"\nUpdated.\n", NOTE]):
            recovered = call("owner", "knowledge", "read", "rule", str(receipt["version"]), receipt["sha256"], raw=True)
            check(recovered == original, "restored project Markdown differs")
        check(delivery["issue_id"] == delivery["run_id"] == 1 and delivery["accepted_by"] == "main"
              and delivery["actual_path"] == str(DELIVERY) and delivery["accepted_sha256"] == saved["signed"]
              and digest(opened) == saved["signed"], "recovered delivery differs")
    restored_report = (project / REPORT).read_bytes()
    report_hash = digest(restored_report)
    check(restored_report == SOURCE and report_hash == saved["input"], "recovered selected report differs")
    report_stat = os.stat(project / REPORT)
    delivery_stat = os.stat(project / DELIVERY)
    check((report_stat.st_mode & 0o777) == saved["input_mode"], "report mode changed")
    check((delivery_stat.st_mode & 0o777) == saved["signed_mode"], "signed mode changed")
    check(report_stat.st_uid == delivery_stat.st_uid == os.getuid(), "restored files have wrong uid")
    check((project / "unselected.txt").read_text() == "left alone\n", "unselected file changed")
    print(json.dumps({"source_stopped": True, "distinct_clusters": True, "same_bound_root": True,
                      "issue": 1, "run": 1, "plan_sha256": saved["plan"],
                      "selected_sha256": digest(NOTE), "report_sha256": report_hash, "accepted_sha256": digest(opened),
                      "unselected_preserved": True, "corrupt_rejected": True, "manual_preserved": True,
                      "db_archive_rejected": True, "db_clean_after_db_archive_refusal": True,
                      "db_clean_after_copy_refusal": True, "db_clean_after_manual_refusal": True,
                      "db_fresh_before_success": True, "selected_modes_restored": True,
                      "selected_uid_matches_current": True, "model_calls": 0}))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--bean", type=lambda x: str(Path(x).resolve(strict=True)), required=True)
    parser.add_argument("--_child", nargs=2, help=argparse.SUPPRESS)
    args = parser.parse_args()
    if args._child:
        step, path = args._child
        check(step in ("source", "restore"), "unknown fixture phase")
        phase(args.bean, Path(path), step)
        return
    with tempfile.TemporaryDirectory(prefix="bean-cold-") as tmp:
        box = Path(tmp)
        project = box / "project"
        (project / REPORT).parent.mkdir(parents=True)
        (project / REPORT).write_bytes(SOURCE)
        os.chmod(project / REPORT, 0o640)
        (project / "unselected.txt").write_text("left alone\n")
        nonce = secrets.token_urlsafe(32)
        (box / "fixture-id").write_text(nonce)
        env = {k:v for k,v in os.environ.items() if k in ("PATH","PG_BIN","PG_DUMP","PG_RESTORE","LANG","TMPDIR")}
        env["BEAN_RECOVERY_ID"] = nonce
        for role in ("OWNER","MAIN","WORKER"):
            env["BEAN_RECOVERY_"+role] = secrets.token_urlsafe(32)
        for step in ("source","restore"):
            if step == "restore":
                # Only these two synthetic files were written by this fixture.
                (project / REPORT).unlink()
                (project / DELIVERY).unlink()
            subprocess.run(["sh", WRAP, sys.executable, Path(__file__).resolve(), "--bean", args.bean,
                            "--_child", step, box], env=env, check=True, timeout=140)


if __name__ == "__main__":
    main()
