# Worker 执行引擎、Outbox、Brain 记忆与 MCP 边界地图

> 返回技术索引：[Index.md](Index.md) ｜ 现行契约：[worker-and-memory.md](../../docs/spec/worker-and-memory.md)

## 1. Worker 执行引擎（`internal/workerengine` & `cmd/bean-worker`）

### 1.1 心跳竞态与回收铁律（[heartbeat.go](../../internal/workerengine/heartbeat.go)）

- 周期固定 `heartbeatInterval = 30s`（配合控制面 2 分钟宽限与 10 秒 HTTP 超时）。
- `runWithHeartbeat` 遵循严格 3 步防脏写顺序：
  1. **开工前先同步打一次心跳**确认所有权（防重放启动已失租）。
  2. `task, cancel := context.WithCancelCause(ctx)` 传给 `work`，心跳协程收到控制面明确拒绝立刻 `cancel(err)` 掐断 `work`。
  3. **`defer` 顺序锁定**：先 `stop()` 停心跳 → 阻塞 `<-done` 等心跳协程退出 → 检查 `context.Cause(task)`，只要心跳收到明确拒绝，**永远覆盖 `work` 的返回值**，绝不把失租产物写入 Outbox。

### 1.2 上下文预取、写回重试与 WarmPool

- **任务简报预取**（[prefetch.go](../../internal/workerengine/prefetch.go)）：`PrepareTaskBrief` 在开工前由 Go 代码一次性打包任务背景、仓库契约、Top 记忆卡并按 `staticDigest` 缓存，消除模型启动后的多轮确定性查库空转。
- **纯 HTTP 写回重试**（[writeback.go](../../internal/workerengine/writeback.go)）：已完成的交付回写失败时仅做指数退避 HTTP 重试，绝不重跑大模型。
- **单槽零上下文预热池**（[warm_pool.go](../../internal/workerengine/warm_pool.go)）：`WarmPoolCapacity = 1`，默认关闭，仅面向支持会话解耦的驱动；预热参数 `WarmStartOptions` 仅含 `Harness` 与 `Model`，严禁携带项目 ID、仓库、记忆或凭据；认领前必须 `Probe` + `Validate(target)`。
- **Headless PTY 执行**（[pty_linux.go](../../internal/workerengine/pty_linux.go)）：托管真实 CLI 的 PTY，按状态变化向控制面上报 `WorkflowAgentStatus` 与 `attach_session`。

### 1.3 已知未闭环项

- [cmd/bean-worker/main.go](../../cmd/bean-worker/main.go) 的 `runDaemon` 目前仅定时调用 `workercli.ListEligibleRuns` 打印待执行列表，**尚未实现自动 `claim` 并拉起 `run-pty` / `run-once` 的完整无人值守循环**。

## 2. 本地原子 Outbox 与墓碑防重跑（[internal/outbox/workflow.go](../../internal/outbox/workflow.go)）

- 持久化目录：`pending-workflow/<project_id>/<run_id>/attempt-<n>/`。
- **先落盘后传输**：`SaveWorkflowCompletion` / `SaveWorkflowReviewCompletion` 先写 `sha256`，再写 `completion.json`（内部走目录锁 + `.saving-*` 临时文件 + 非覆盖原子改名）。
- **确认后留墓碑**：收到控制面确认回执且摘要一致后，`confirm()` 仅删除 `completion.json`，**故意保留 `sha256` 文件作为墓碑**；若同一 attempt 再次触发，检测到有墓碑无正文直接拒绝重跑。

## 3. 中央记忆系统（`internal/brain`）与外部知识桥（`internal/qbase`）

### 3.1 `internal/brain` 红线（[card.go](../../internal/brain/card.go) · [extract.go](../../internal/brain/extract.go) · [sync.go](../../internal/brain/sync.go)）

- **绝不写业务仓库**：所有记忆存于中央目录（默认 `~/.bean/brain/<slug>/` 或绑定 vault 下对应目录），`slug` 由 Git `origin` remote 归一化生成。
- **严格容量上限**：活跃卡片存 `brain/<id>.md`（`pitfall` / `constraint` / `preference`），硬限 **单卡 ≤ 1536 字节、单项目 ≤ 15 张**；长内容归档至 `notes/*.md`（单篇 ≤ 64 KiB）。
- **相关性注入与过期降权**（[assemble.go](../../internal/brain/assemble.go)）：启动支持 `SystemPromptFlag` 的 CLI 时按相关度组装片段并记录 `ContextReceipt`，仓库自身 `AGENTS.md` / `CLAUDE.md` 优先级高于个人记忆；超期或关联文件已删标 `Stale` 降权。
- **后台提炼与待审队列**（[extract.go](../../internal/brain/extract.go) · [pending.go](../../internal/brain/pending.go)）：主会话正常退出后低耗提炼候选项进本地待审队列，人工确认后写入活跃卡。
- **乐观锁跨机同步**（[sync.go](../../internal/brain/sync.go)）：对接控制面 `GET/PUT /v2/projects/{project_id}/brain`，携带 `If-Match` 整数版本号；`snapshotDigest` 仅对语义内容求哈希（忽略卡片修订号与时间戳），避免并发相同内容误报冲突；真冲突时降级进待审队列不覆盖本地数据。

### 3.2 `internal/qbase` POSIX 安全读取（[vault_unix.go](../../internal/qbase/vault_unix.go)）

- 仅允许绝对路径打开 vault，全程 `unix.Open` / `unix.Openat` 配合 `O_NOFOLLOW | O_DIRECTORY | O_CLOEXEC` 防路径竞态与符号链接逃逸。
- 校验 `st.Nlink == 1` 防硬链接逃逸，使用 `(Dev, Ino)` 身份核查源目录与目标目录无物理重叠，导出使用独占创建与非覆盖改名防覆盖现有笔记。

## 4. 本地 MCP 工具桥边界（[internal/mcp/server.go](../../internal/mcp/server.go)）

- 通过 stdio 承载换行分隔 JSON-RPC 2.0（`bean-server mcp`），所有权限裁决仍 100% 留在控制面 HTTP 服务。
- **暴露工具白名单**：
  - V2 工具：`bean_draft_plan`、`bean_get_plan`、`bean_dispatch_issue`、`bean_search_workflow_notes`、`bean_get_delivery`、`bean_get_accepted_work_note`。
  - 兼容/检索工具：`bean_delegate`、`bean_inbox`、`bean_get_run`、`bean_events`、`bean_knowledge_search`。
- **绝对禁区**：MCP 工具桥**不提供方案批准（approve）和交付签收（accept）工具**，防止主 Agent 越权自批自签。
