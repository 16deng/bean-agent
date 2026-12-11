#!/bin/sh
# Build portable clients from the committed tree. Run inside the BeanAgent repository.
set -eu
if [ "$#" != 1 ]; then echo "usage: sh scripts/package-client.sh NEW_OUTPUT_DIRECTORY" >&2; exit 2; fi
repo=$(git rev-parse --show-toplevel)
revision=$(git -C "$repo" rev-parse --verify 'HEAD^{commit}')
case "$1" in
    /*) output=$1 ;;
    *) output="$PWD/$1" ;;
esac
if [ -e "$output" ] || [ -L "$output" ]; then
    echo "package output must be a new directory" >&2
    exit 2
fi
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
mkdir "$temp/pkgs"
# Build from a clean checkout of the selected commit, including VCS metadata.
# The caller's modified and untracked files never enter the package.
git init -q --template= "$temp/src"
git -C "$temp/src" fetch -q --depth=1 --no-tags "$repo" "$revision"
git -C "$temp/src" -c core.hooksPath=/dev/null checkout -q --detach "$revision"
cd "$temp/src"
for os in linux darwin; do
    for arch in arm64 amd64; do
        name=bean-agent-${revision}-${os}-${arch}
        pkg="$temp/$name"
        mkdir "$pkg"
        CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -buildvcs=true -o "$pkg/bean" ./cmd/bean
        cp scripts/install-client.py "$pkg/install.py"
        cp docs/install-client.md "$pkg/INSTALL.md"
        python3 - "$pkg" "$revision" "$os" "$arch" <<'PY'
import hashlib, json, sys
from pathlib import Path
root = Path(sys.argv[1])
files = {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in sorted(root.iterdir())}
(root / "manifest.json").write_text(json.dumps(dict(commit=sys.argv[2], os=sys.argv[3], arch=sys.argv[4], files=files), indent=2) + "\n")
PY
        tar -czf "$temp/pkgs/$name.tar.gz" -C "$temp" "$name"
    done
done
python3 - "$temp/pkgs" <<'PY'
import hashlib, sys
from pathlib import Path
root = Path(sys.argv[1])
with (root / "SHA256SUMS").open("w") as output:
    for archive in sorted(root.glob("*.tar.gz")):
        print(hashlib.sha256(archive.read_bytes()).hexdigest(), " " + archive.name, file=output)
PY
mkdir "$output"
for file in "$temp"/pkgs/*; do cp "$file" "$output/"; done
printf 'Built %s in %s\n' "$revision" "$output"
