# BA-05 双原生会话独立复测

产品候选为 ede5b8d2830460c4a2b770a756183833cf6c6da7，树为 abcdc97845acad4020b1efd95a854565f4fc40fd。独立复测基线为 e19a115d8a86e4aaa1ac73bfe38d1446369a687b。测试开始前从候选生成 Git 归档并检查内嵌 SHA，在 WSL2 Ubuntu 的 Linux 文件系统上重新解包。

## 实际结果

Windows 上的 WSL2 用单机 Linux 回环网络，Go 1.27.5、临时 PostgreSQL 16.16、Codex CLI 0.174.0 和 gpt-6.2-sol。输入是合成 Go 账本。方案批准和业务签收使用本次试验专用的 owner 和 main。模型进程在每个场景中启动两个原生会话。公开回执中的会话标识经过 SHA-256 处理，测试摘要、源码与 Go 输出以实际字节保留。

| 场景 | 现象 | 记录 |
| --- | --- | --- |
| 首个结果回执在提交后丢失 | 执行会话先复现 Go 失败，修复后测试通过。Run 1、尝试 QG6ZUOHGQZAHG6WFLLHWE4EGGQ 的工作机文件在丢回执前已经可重新读取。控制端对同一 SHA-256 返回 applied 和 already_applied。前台照常回答 42，原讨论打开实际写回文件和报告后，main 显式签收同一版本。PostgreSQL 中各有一条交付和签收事件。 | [回执](observed/primary.json) · [实际差异](observed/repair.diff) · [失败](observed/go-test-before.txt) · [通过](observed/go-test-after.txt) |
| 持续丢掉两个结果回执 | 控制端保留一条交付事件。工作机留存原字节供补交，仍无写回文件或签收记录。 | [回执](observed/persistent-loss.json) · [重开后文件](observed/persistent-loss-pending.go.txt) |
| 控制端明确拒绝提交 | 夹具只在转发层替换请求摘要。控制端返回 409 artifact_mismatch，原始文件仍可从工作机读取，只观察到一次提交。零交付、零签收。 | [回执](observed/explicit-reject.json) · [重开后文件](observed/explicit-reject-pending.go.txt) |
| 原讨论打开之后手改交付文件 | 正常写回后，夹具修改已打开的副本。控制端拒绝签收并返回 409 artifact_pending，保留手改字节和原文件。零签收。 | [回执](observed/change-after-open.json) |
| 未选文件和获批摘要 | 两个沙箱均拒绝读取未选文件。附加测试核对 CLI 的实际返回值和临时产品数据库的 8 张表，未发现未选文件路径、原字节、编码或摘要。执行会话只读取 43 字节获批概要，处于 52 字节预算内。 | [附加回执](observed/storage-audit.json) · [数据库检查](observed/storage-audit.log) |
| 仓库回归 | 构建、vet、临时 PostgreSQL 全包和全包竞态通过。 | [常规](observed/regression.log) · [竞态](observed/race.log) |

首个成功场景的写回源码为 173 字节，SHA-256 为 bcc8632054b8594c588ac769c47c8e6178f36ed377e767c9c59f1e68c06c243c。observed/SHA256SUMS 记录这里的脱敏产物。

## 复跑

在已登录 Codex CLI 的非 root Linux 上运行，需 Git、Bash、Go、Python 3 和 PostgreSQL 工具。PG_BIN 可指向包含 initdb、pg_ctl、postgres、pg_dump 和 pg_restore 的目录。全包竞态还需适用的 C 编译器。

~~~bash
git clone --branch codex/evidence-ba05-native-result-only https://github.com/16deng/bean-agent.git bean-ba05-evidence
cd bean-ba05-evidence
ba05=$(mktemp -d)
ba05_head=ede5b8d2830460c4a2b770a756183833cf6c6da7
git -c core.autocrlf=false -c core.eol=lf archive --format=tar --output="$ba05/candidate.tar" "$ba05_head"
bash docs/evidence/ba05-native/replay.sh "$ba05/candidate.tar" "$ba05/replay"
cd "$ba05/replay/source"
go build -mod=readonly ./...
go vet ./...
sh scripts/test-postgres.sh go test -count=1 ./...
CGO_ENABLED=1 sh scripts/test-postgres.sh go test -race -count=1 ./...
~~~

replay.sh 校验归档头并在新目录解包。Go overlay 将负例测试和数据库检查加入编译。负例沿用 BA-05 旧候选复测的夹具，只统一文件换行。数据库检查在现有真实 CLI 试验结束时读取临时数据库。产品候选源码保持原样。真实模型生成的有效修复、模型会话和尝试编号可能随运行而变化，断言根据该次实际字节比较回包、交付和签收。
