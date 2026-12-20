# 将 V2 已签收工作记录导出到 qbase

`bean qbase export-work-note` 把 owner 已签收的 V2 工作记录（见 [读取 owner 已签收交付的精确工作记录](v2-accepted-work-note-read.md)）以纯 UTF-8 Markdown + YAML frontmatter 格式安全落盘到本地 `qbase` vault（或兼容普通目录）的 `<project-dir>/bean/notes/`。

```sh
bean qbase export-work-note PROJECT DELIVERY SHA256 \
  --vault /path/to/vault \
  --project-dir projects/ledger \
  [--name custom.md]
```

## 权限与安全边界

- **仅 owner 凭据可导出**：命令从环境读取 `BEAN_ADDR` 与 `BEAN_TOKEN`（绝不从 vault 本地文件读取地址或凭据），先向控制端核验 `owner` 项目登记身份，再读取并二次校验精确的已签收工作记录与 `body_sha256`。`main`、工作机或未授权凭据会被拒绝，且不会在 vault 中创建目录或文件。
- **仅导出 owner 已签收的精确版本**：未签收、仅 `main` 签收、摘要错配、外项目错配或无工作记录的交付都会被拒绝。导出是纯只读操作，不会修改 PostgreSQL 中的 Run、交付、笔记或共享状态。
- **qbase 目录红线硬校验**：`--project-dir` 仅允许位于 `projects/<slug>/...` 下；指向 `raw/`、`works/`、`daily/`、`inbox/`、`.qbase/`、`.git/`、`assets/blobs/`、`wiki/`、`domains/` 或 vault 根以及符号链接劫持，会在发出任何网络请求前直接拒绝。
- **零覆盖冲突保留**：默认文件名为 `<DELIVERY>.md`（可用 `--name FILE.md` 指定合法 `.md` 文件名）。重复导出相同内容幂等返回 `state: "existing"`；若目标文件已被用户手改，原文件原样保留并写入确定性备用名 `<stem>-bean-<sha8>.md`（`fallback: true`）；若主文件与备用文件均被手改，保留两份手稿并返回 `file_conflict`。
- **脱敏输出**：成功输出的 JSON 回执与失败 stderr 均不含宿主机绝对路径；不会自动修改 `README.md`、`wiki/index.md`、`wiki/log.md`，也不依赖本机安装 `qbase` CLI。

## 导出文件格式

导出文件以不可变 YAML frontmatter 记录溯源标识，空行后逐字节保留已核对 `body_sha256` 的原始 UTF-8 正文：

```markdown
---
bean_schema: bean.qbase.work_note/v1
project_id: proj_ledger
delivery_id: delivery_01ab...
delivery_digest: <64-hex-sha256>
run_id: run_01cd...
note_id: work_note_01ab...
body_sha256: <64-hex-sha256>
accepted_by: owner
---

<原始工作记录 UTF-8 正文>
```

## 复验命令

- 单元测试与 HTTP/CLI 端到端测试（无外部数据库依赖）：
  `go test -count=1 -v ./internal/qbase && go test -count=1 -v -run '^TestQBase' ./cmd/bean`
- 真实 PostgreSQL 与控制端集成测试：
  `sh scripts/test-postgres.sh go test -count=1 -v ./cmd/bean -run '^TestQBaseExportWorkNotePostgres$'`

从 qbase 只读选材冻结导入 V2 笔记见 [从 qbase 只读选材冻结发布到 V2 项目知识](qbase-note-import.md)。
