# K-05 独立复测与重放

同一 Run 的原工作进程退出后，所有者核对停工并预约替代尝试。替代尝试完成领取和开工后应能读取原获批笔记。交付在原讨论打开实际写回的 Go 源码，按精确摘要签收，控制端进程重启后回读同一版本。任务来自 [#31](https://github.com/16deng/bean-agent/issues/31)。

## 测试版本

| 用途 | 提交 |
| --- | --- |
| 窄修复基线，#30 合入 master | `ef43af5c5b5aa53b69e79dbcd8cf72f3c6db937d` |
| 窄修复候选 | `af9aa57de544e133628ab0636959dcc342d1a002` |
| 联合红，#30 与 #25 的同一合成基线 | `3ce5f37dba829ed71817542b87efee5d24a87917` |
| 联合绿，在联合红上应用同一 SQL 修复 | `8da39107d18b5ea00ae7606eabc0b665eeb5f217` |

联合红的两个父提交是 `8fd9e3bc620ce296a1d22a94b4eef8e49e156a9e`（[#30](https://github.com/16deng/bean-agent/pull/30)）和 `108f8e96c5ed81c4cc1917d61c6388daa14abc10`（[#25](https://github.com/16deng/bean-agent/pull/25)）。联合基线保留两侧的批准选择、读取笔记和受控重试流程，修合成夹具的批准选择以匹配控制端方案。联合红、绿及证据分支依次相接。窄修复基于包含 #30 的主线，完整重试路径在包含 #25 的联合候选运行。

## 重放

用非 root 的 Linux 用户运行，准备 Git、Bash、Go 和 PostgreSQL 服务端工具。竞态版需要可用的 C 编译器。`PG_BIN` 可指向含 `initdb`、`pg_ctl`、`postgres` 的目录，默认由 `pg_config --bindir` 找到。脚本每次启动独立的临时数据库簇和控制端进程，使用本地 Unix socket 和回环 HTTP。

```bash
git clone --branch codex/evidence-k05-retry https://github.com/16deng/bean-agent.git bean-k05-replay
cd bean-k05-replay
set -e
k05_tmp=$(mktemp -d)
k05_test=docs/evidence/k05/testdata
k05_red=3ce5f37dba829ed71817542b87efee5d24a87917
k05_green=8da39107d18b5ea00ae7606eabc0b665eeb5f217
k05_narrow=af9aa57de544e133628ab0636959dcc342d1a002
git archive --output="$k05_tmp/red.tar" "$k05_red"
git archive --output="$k05_tmp/green.tar" "$k05_green"
git archive --output="$k05_tmp/narrow.tar" "$k05_narrow"
bash "$k05_test/run-one.sh" "$k05_tmp/red.tar" red "$k05_tmp/red"
bash "$k05_test/run-one.sh" "$k05_tmp/green.tar" green "$k05_tmp/green"
GOFLAGS=-race bash "$k05_test/run-one.sh" "$k05_tmp/green.tar" green "$k05_tmp/race"
for k05_case in green race; do
  k05_out="$k05_tmp/$k05_case"
  k05_go="$k05_out/bean-deliveries/run-1/ledger/range.go"
  cmp "$k05_test/snapshot/range.go" "$k05_go"
  cmp "$k05_test/snapshot/knowledge.md" "$k05_out/knowledge.md"
  sha256sum "$k05_go" "$k05_out/knowledge.md"
done
bash "$k05_test/run-clean-checks.sh" "$k05_tmp/narrow.tar" "$k05_tmp/narrow"
bash "$k05_test/run-clean-checks.sh" "$k05_tmp/green.tar" "$k05_tmp/joint"
```

`run-one.sh` 通过 Go overlay 加载[联合夹具](testdata/joint_knowledge_test.go)。红版重放脚本要求 Go 退出 1，同时要求失败位置准确落在数据库进入 `retry_running` 后的笔记读取。两个绿版均要求 Go 退出 0。夹具对照写回源码和重启后回执中的原字节、摘要和 Go 回归测试结果。`cmp` 另把生成的文件同证据目录的快照逐字节比较。

## 实际结果

独立测试角色在 WSL2 Ubuntu 24.04.5、Go 1.27.5、PostgreSQL 16.16 上实跑。控制端和原工作程序在各自的 Go 子进程中运行，替代工作由确定性 Go 夹具驱动。`owner`、`main` 和 `worker` 均为合成角色。此次覆盖合成工程签收。真实模型、跨设备网络、真人授权与业务签收仍待相应验收。

| 验收 | 观察记录 |
| --- | --- |
| 初次开工与替代开工 | 初次尝试开工前为 404，开工后读取 63 字节。替代尝试在红版收到 404，绿版普通和竞态复跑都收到 200。 [红](independent/red/test.log) · [绿](independent/green/test.log) · [竞态](independent/race/test.log) |
| 有关拒绝 | 旧尝试、失联、预约、领取未开工、错误摘要、跨 Run、完成和批准被取代均拒绝读取。主会话调用工作接口为 403。拒绝体只有错误码。 [HTTP 结果](independent/green/test.log) |
| 原讨论写回与精确签收 | `bean open 1` 打开 173 字节源码，错误摘要被拒，Go 回归退出码为修复前 1、修复后 0。终止并重新启动控制端进程后，仍可通过原讨论打开同一源码并读取签收回执及原批准快照。 [重启后回执](testdata/snapshot/signed-inspection.json) · [源码](testdata/snapshot/range.go) · [63 字节笔记](testdata/snapshot/knowledge.md) |
| 窄候选和联合绿的常规测试 | 临时 PostgreSQL 下的 `ci/check_go.sh` 与四项定向竞态测试均通过。 [窄候选](independent/narrow/) · [联合绿](independent/joint/) |

| 对象 | SHA-256 |
| --- | --- |
| 精确获批笔记，UTF-8 BOM 和两处 CRLF | `e698389cdf093c5685c556efe5775eb129b35e0dd6ddb882b3ed7bf173de3261` |
| 原批准方案 | `46b239451153db08ff28a54de1e6fadaa87e4879bcd757f06594fca57cca3589` |
| `ledger` 讨论中 issue 1、Run 1 的签收源码 | `bcc8632054b8594c588ac769c47c8e6178f36ed377e767c9c59f1e68c06c243c` |
