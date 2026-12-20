# 从 qbase 只读选材冻结发布到 V2 项目知识

`bean qbase import-note` 允许项目所有者从本地 `qbase` vault（或兼容普通目录）显式选定单个只读文件（或精确 UTF-8 字节区间），校验目录红线后按内容 SHA-256 冻结发布为 `bean_v2_notes` 的新版本，并在 `source_json` 中保留脱敏来源元数据。

```sh
bean qbase import-note PROJECT ALIAS EXPECTED_VERSION \
  --vault /path/to/vault \
  --path wiki/month-boundaries.md \
  [--project-dir projects/ledger] \
  [--start 0 --end 2048]
```

查询某个已导入 V2 笔记版本的 qbase 来源元数据：

```sh
bean qbase note-source PROJECT ALIAS VERSION
```

## 权限、边界与隔离约定

- **仅 owner 可导入**：控制端通过 `PUT /v2/projects/{project_id}/notes/{alias}/qbase-import` 严格校验 `owner` 凭据与乐观版本 `expected_version`（`0` 表示新建，`stale_revision` 表示版本过期）。相同内容与相同来源的重试幂等返回原回执；修改来源元数据或正文内容以同一预期版本重发会被拒绝。
- **默认私有，不自动共享**：新导入版本仅写入 `bean_v2_notes`，不会写入 `bean_v2_shared_notes`。`main` 和工作机会话默认不可见；只有在 `owner` 批准的 V2 方案中显式选入该精确版本后，才对 `main` 检索和已开工的 Worker 分层读取可见。`GET /v2/projects/{project_id}/notes/{alias}/versions/{version}/qbase-source` 对 `owner` 返回本项目任意已导入版本的来源，对当前 `main` 仅返回已共享版本的来源，未共享版本拒绝访问。
- **原文件修改不影响已冻结版本**：导入后修改或删除本地 vault 源文件，已冻结在 PostgreSQL 中的版本字节与摘要保持不变；导入过程也绝不修改原 vault 文件。
- **qbase 只读来源红线**：`--path` 仅允许 `raw/`、`domains/`、`wiki/`、`projects/` 下的单链接常规文件（拒绝 `works/`、`daily/`、`inbox/`、`.qbase/`、`.git/`、`assets/blobs/`、隐藏段、路径穿越、符号链接、硬链接、FIFO 与 Unix socket）。传入可选 `--project-dir` 时，还会拒绝读取 `<project-dir>/bean` 输出目录内的文件。
- **8192 字节限制与 UTF-8 精确切片**：单篇 V2 笔记保持最大 8192 字节 UTF-8、非空白且无 NUL 字节的约束。源文件超过 8192 字节时不会静默截断，而是报错提示使用成对的 `--start` / `--end`（0-based、左闭右开 UTF-8 字节区间）；若切点落在多字节 UTF-8 字符中间则直接拒绝。
- **脱敏溯源**：存入 `source_json` 与返回 JSON 的来源字段仅包含 `kind: "qbase_file"`、可选无路径字符的 `vault_name`、规范相对路径 `rel_path`、原文件完整摘要 `source_sha256` 与可选 `range_bytes`，绝不记录宿主机绝对路径。

导出已签收工作记录到 qbase 见 [将 V2 已签收工作记录导出到 qbase](qbase-work-note-export.md)。

## 复验命令

- 单元测试与 HTTP/CLI 端到端测试（无外部数据库依赖）：
  `go test -count=1 -v ./internal/domain ./internal/qbase ./internal/client && go test -count=1 -v -run '^TestQBase' ./cmd/bean`
- 真实 PostgreSQL 与控制端集成测试：
  `sh scripts/test-postgres.sh go test -count=1 -v ./internal/store/postgres -run '^TestWorkflowNote' && sh scripts/test-postgres.sh go test -count=1 -v ./cmd/bean -run '^TestQBaseImportNotePostgres$'`
