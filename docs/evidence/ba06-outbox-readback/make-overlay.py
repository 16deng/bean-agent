import json
import pathlib
import sys

src = pathlib.Path(sys.argv[1]).resolve()
qa = pathlib.Path(sys.argv[2]).resolve()
work = pathlib.Path(sys.argv[3]).resolve()
files = src / "internal/project/files.go"
body = files.read_text()
for head, injection in {
    "func (h *Host) ReadCopy(path string) ([]byte, error) {": 'if err := qaOutboxDiskFault("read", path); err != nil { return nil, err }',
    "func (h *Host) SaveCopy(path string, b []byte) error {": 'if err := qaOutboxDiskFault("write", path); err != nil { return err }',
}.items():
    if body.count(head) != 1:
        raise SystemExit(f"missing unique disk boundary: {head}")
    body = body.replace(head, head + "\n\t" + injection)
shadow = work / "files.go"
shadow.write_text(body)
build = {
    str(files): str(shadow),
    str(src / "internal/project/outbox_boundary_qa.go"): str(qa / "outbox_boundary_qa.go"),
}
tests = {str(src / "cmd/bean/outbox_eio_qa_test.go"): str(qa / "outbox_eio_qa_test.go")}
for label, overlay in (("build", build), ("test", tests)):
    (work / f"{label}.json").write_text(json.dumps({"Replace": overlay}))
