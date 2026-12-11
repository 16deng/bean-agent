# PR #22 公共候选与实际集成的独立 QA

复测 `sol_07_qa`。公共候选为 `6c0373c5e9f7a711c3120b0fcd968c434f7e9b21`，Git 树 `1690799ba48e756a4e19d2d914f7f2d752f3814e`。GitHub 记录在 2026-12-11 10:42:45（UTC+08:00）合入 master。实际合并提交为 `191274f7c9cda19c8c4bd6556af8cfd273b4142f`，树 `ab912dde01794475136855b7f22c01dfe7e77d7b`，第一父为 `deec7aa308419073ef4d6fd2ba633021c8dc608b`，第二父为公共候选。[PR #22](https://github.com/16deng/bean-agent/pull/22)

## 合并前启动的 EIO 复测

| 方式 | 日志首写（UTC+08:00） | 日志末次写入（UTC+08:00） | 结果 |
| --- | --- | --- | --- |
| 普通 | 10:41:51.5635939 | 10:42:01.2945742 | 8 项通过，用例耗时 6.403 秒，合并前完成。 |
| 竞态 | 10:42:04.9089471 | 10:42:45.3806073 | 8 项通过，用例耗时 34.886 秒。合并前启动，末次写入与 GitHub 秒级合并记录同秒。 |

同一探针在已完整写入两文件后注入首次读摘要 EIO。Run 保持 `running`，故障期间零失联、提交和写回。读恢复后按原尝试补交 173 字节，`applied`、交付 1、签收 0。部分写、缺件、手改、错误完成和写回回执的断言均通过。[截取报告](public-a-premerge.txt)

## 可复跑命令

使用 README 所列工具和环境，从证据分支检出根目录运行。首条对公共 A 运行合前记录的两个 Go 测试入口，普通与竞态分别编译正常 CLI 和只注入 I/O 错误的 CLI。后两条分别复跑公共 A 与实合树。

```sh
git fetch https://github.com/16deng/bean-agent.git refs/heads/master
bash docs/evidence/ba06-outbox-readback/replay-public.sh . a io
bash docs/evidence/ba06-outbox-readback/replay-public.sh . a all
bash docs/evidence/ba06-outbox-readback/replay-public.sh . merge all
```

`io` 使用 `sh scripts/test-postgres.sh go test -count=1 -v -overlay=<临时目录>/test.json -run '^(TestLauncherLocalOutboxIOBoundary|TestUnverifiedPendingOutboxStaysLocal)$' ./cmd/bean`，竞态版本加 `-race`。合并后回归已于 10:45:54 启动，完整阶段记录另附。 [复跑脚本](replay-public.sh)