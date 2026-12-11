# BA-08 同一编程 Run 换主复测

`TestKnowledgeSurvivesMainHandoff` 在临时 PostgreSQL 19.0 和 Go 1.27.5 上通过竞态检测，退出码 `0`。输入是已公开的 `master` 提交 `fb29fa7b4be312e3a2ba02c727cae0e60e53ebfb` 和 #36 提交 `156d49923bceb849d8179b42e3a74b5bafe24d8e`。两者合成的 Git 树为 `0ec8fdb5dc35d07e043985c72ccc205b0bc6a20b`。

- `ledger` 讨论中，原 Issue `1`、Run `1` 的已开工 attempt 在 owner 换主前后都精确读取同一 46 字节概要。首个 owner 批准及其绑定的计划和知识均可读回。概要 SHA-256 为 `605ec062ebb8adb52783c040b75bf743bc6a65d04a0b6c34e53c766d524823ad`。
- 旧主的新派工和签收均返回 `unauthenticated`。新主打开同一 Issue 的落盘源码时仍待签收，随后以打开的 173 字节显式签收。文件 SHA-256 为 `bcc8632054b8594c588ac769c47c8e6178f36ed377e767c9c59f1e68c06c243c`。真实 Go 评分从基线退出码 `1` 变为修复退出码 `0`。
- 控制端进程重启后，新主读回同一签收和文件。worker 对原 attempt 的补报返回 `already_applied`。真实数据库记录一次批准、一次换主、一次交付和一次签收，只有一条 Run 和一条 Issue。

本次使用单机、合成身份和项目既有的月界 Go 夹具，固定替换 `InMonth` 的返回表达式，模型调用数为 `0`。控制端重启后使用原临时数据库和项目目录。公开日志与回执使用 `attempt-1` 标识同一 attempt。

## 复跑

在 Linux 或 WSL 使用非 root 用户、支持 `merge-tree --write-tree` 的 Git、支持 `-race` 的 Go 和 C 编译器，以及 `initdb` 和 `pg_ctl`。`PG_BIN` 可指向 PostgreSQL 二进制目录，默认从 `pg_config` 读取。Go 版本与依赖取自合成树的 `go.mod`。

```bash
git clone --branch codex/evidence-ba08-handoff-knowledge https://github.com/16deng/bean-agent.git
GOWORK=off go -C bean-agent mod download
cd bean-agent/docs/evidence/ba08-same-run
sha256sum -c SHA256SUMS
bash replay.sh /tmp/ba08-same-run-replay
(cd /tmp/ba08-same-run-replay && sha256sum -c SHA256SUMS)
```

输出目录须尚未创建。脚本从公开远端抓取两个固定提交，重建并校验合成树，随后在临时工作目录通过 `go test -overlay -race` 运行原夹具。模块解析使用已有缓存，测试使用私有 PostgreSQL Unix socket 和本机 HTTP 回环。复跑输出包括原始源码、打开的源码、两次 Go 测试输出、回执、日志及其 SHA-256。

[竞态检测日志](race.log) · [脱敏回执和事件](receipt.json) · [发布材料的 SHA-256](SHA256SUMS) · [复跑脚本](replay.sh) · [合成测试](testdata/same_run_test.go)
