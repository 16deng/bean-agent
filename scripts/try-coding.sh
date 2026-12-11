#!/bin/sh
# One disposable ledger and private PostgreSQL. Approval requires an owner TTY.
set -eu
umask 077
case "${1:-}" in
 --inside) shift ;;
 ''|--scripted) exec sh scripts/test-postgres.sh sh "$0" --inside "$@" ;;
 *) echo "usage: sh scripts/try-coding.sh [--scripted]" >&2; exit 2 ;;
esac
repo=$(pwd -P)
d=$(mktemp -d "${TMPDIR:-/tmp}/bean-coding-trial.XXXXXXXX")
mkdir -p "$d/project/ledger" "$d/project/private"
cp "$repo/internal/coding/testdata/range.go" "$d/project/ledger/range.go"
key(){ od -An -N32 -tx1 /dev/urandom | tr -d ' \n'; }
key > "$d/project/private/unselected.md"
go build -o "$d/bean" ./cmd/bean
owner=$(key); main=$(key); worker=$(key)
BEAN_DATABASE_URL="$BEAN_TEST_DATABASE_URL" BEAN_ADDR=127.0.0.1:0 BEAN_OWNER_TOKEN="$owner" BEAN_MAIN_TOKEN="$main" BEAN_WORKER_TOKEN="$worker" BEAN_PROJECT_ROOT="$d/project" "$d/bean" serve > "$d/service.log" 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true' EXIT
trap 'exit 1' INT TERM HUP
i=0; while ! grep -q '^BeanAgent listening on 127.0.0.1:' "$d/service.log"; do
 i=$((i+1)); if [ "$i" -ge 100 ];then echo 'Cannot start trial service' >&2;exit 1;fi; sleep .1
done
BEAN_ADDR=$(sed -n 's/^BeanAgent listening on //p' "$d/service.log");export BEAN_ADDR
BEAN_TOKEN="$main" "$d/bean" draft-code main > "$d/plan.json"
digest=$(sed -n 's/^.*"sha256":"\([a-f0-9]\{64\}\)".*$/\1/p' "$d/plan.json");[ "${#digest}" -eq 64 ]
echo '请核对合成账本的目标、源码路径、只读测试摘要、交付路径及签收人。'
BEAN_TOKEN="$owner" "$d/bean" show 1
printf '%s\n' '确认用两个真实 Codex 会话修复该 Go 文件时输入 APPROVE，直接回车会退出。'
IFS= read -r answer </dev/tty
if [ "$answer" != APPROVE ];then echo '本次未批准，不会派工。';exit 0;fi
BEAN_TOKEN="$owner" "$d/bean" approve 1 "$digest" > "$d/approval.json"
unset owner
if ! BEAN_OUTBOX="$d/outbox" BEAN_TEST_CANARY="$d/project/private/unselected.md" BEAN_TOKEN="$main" BEAN_EXECUTOR_TOKEN="$worker" "$d/bean" live-code 1 "$digest" "$@" > "$d/receipt.json"; then
 BEAN_TOKEN="$main" "$d/bean" status > "$d/status.json" || true
 BEAN_TOKEN="$main" "$d/bean" inbox > "$d/inbox.json" || true
 BEAN_TOKEN="$main" "$d/bean" delivery 1 > "$d/last-delivery.json" 2>/dev/null || true
 printf '本次一次性测试未完成，退出后临时数据库会关闭；项目和诊断快照保留在 %s\n' "$d" >&2
 exit 1
fi
echo "本次实际交付与收据在 $d"
BEAN_TOKEN="$main" "$d/bean" open 1
