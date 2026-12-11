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

## 合并后复测

两份归档均在 2026-12-11T10:45:54+08:00 开始运行，晚于 GitHub 的合并时间。从精确 Git 提交导出并核对提交 ID。实合提交的两个父提交重新做三方合并，生成的树与 GitHub 实合树 `ab912dde01794475136855b7f22c01dfe7e77d7b` 一致。实际路径差异为九个文件。

| 精确对象 | 15 项 CLI 普通 | 15 项 CLI 竞态 | PG 全库普通 | PG 全库竞态 |
| --- | --- | --- | --- | --- |
| 公共 A `6c0373c5e9f7a711c3120b0fcd968c434f7e9b21` | 10:45:54–10:46:22 | 10:46:22–10:47:33 | 10:47:33–10:48:13 | 10:48:13–10:51:26 |
| 实合 `191274f7c9cda19c8c4bd6556af8cfd273b4142f` | 10:45:54–10:46:28 | 10:46:28–10:47:40 | 10:47:40–10:48:50 | 10:48:50–10:53:37 |

时间为 2026-12-11 北京时间（UTC+08:00）。两个运行器均以退出码 0 完成。正式 CLI 的普通和竞态矩阵各包含原 7 项失联、回包丢失、前台 EOF、知识与补交用例，以及 8 项落盘、部分写、文件缺失、手改和错误回执用例。全库普通运行构建、vet 与测试，全库竞态覆盖全部包。竞态下 `cmd/bean` 运行时间分别为 183.041 秒和 272.910 秒。

两份源码中的已完整落盘 EIO 均保持 `running`，故障期无失联、提交或写回，恢复后按原尝试 `applied` 且精确交付一次。两份普通及竞态均验证部分写、缺件、手改和错误回执不会误发剩余操作或清除本地证据。回放使用 WSL2 Ubuntu、Go 1.27.5、临时 PostgreSQL 16.16、固定协议进程和合成工程身份。公开脚本的 `a io` 在 10:49:30–10:50:20 另行实际执行，普通和竞态均通过。[计时与脱敏输出](public-a-postmerge.txt) · [公开复跑脚本](replay-public.sh)
