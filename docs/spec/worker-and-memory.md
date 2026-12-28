# Worker 执行、Outbox、记忆与知识库契约

> 返回 Spec 索引：[README.md](README.md) ｜ 源码地图：[worker-outbox-brain.md](../../.dev/tech/worker-outbox-brain.md)

## 1. Worker 执行与隔离合同

- **Worktree 与沙箱**：每个执行任务在独立 Git worktree 中运行；写前校验路径白名单并拒绝绝对路径、`..` 与 `.git`；交付检查在无网络沙箱下执行；应用补丁到主工作树时若检测到并发手改冲突，自动切换至新分支保存交付，绝不覆盖用户手改。
- **心跳与租约守卫**（[heartbeat.go](../../internal/workerengine/heartbeat.go)）：
  - 执行前先同步确认一次心跳，后台每 30 秒续约（控制面失联宽限 2 分钟）。
  - 退出回收顺序固定为 `stop()` → 等待心跳协程结束 → 检查 `context.Cause`；一旦心跳收到控制面明确拒绝，拒绝结果永远覆盖并发完成的 `work`，严禁把失租结果写入 Outbox。
- **确定性预取与纯 HTTP 写回**（[prefetch.go](../../internal/workerengine/prefetch.go) · [writeback.go](../../internal/workerengine/writeback.go)）：开工前由 Go 代码预打包任务背景、仓库契约与相关记忆卡；提交交付遇网络抖动仅重试 HTTP 写回，绝不重跑大模型。
- **单槽零上下文预热池**（[warm_pool.go](../../internal/workerengine/warm_pool.go)）：默认关闭，容量硬限 `1`；未认领槽严禁持有项目、仓库、记忆或凭据；认领前必须探活并校验目标匹配，用后销毁不复用。

## 2. 本地原子 Outbox 合同（[internal/outbox/workflow.go](../../internal/outbox/workflow.go)）

- 结果发送前必须先落盘 `sha256` 与 `completion.json`（目录锁串行 + `.saving-*` 临时文件 + 非覆盖原子改名）；残留半写临时文件直接报错交人工核对。
- 控制面确认回执且摘要一致后，仅删除 `completion.json` 并永久保留 `sha256` 墓碑，防止同一 Attempt 被重复提交或重跑。

## 3. Central Brain 与三层知识预算合同

- **Central Brain（[internal/brain](../../internal/brain/card.go)）**：
  - 永不向业务仓库写入记忆文件；全部持久化在中央目录（默认 `~/.bean/brain/<slug>/`）。
  - 活跃卡片硬限 **单卡 ≤ 1536 字节、单项目 ≤ 15 张**；长文档归档至 `notes/`（≤ 64 KiB）。
  - 注入优先级：业务仓库 `AGENTS.md` / `CLAUDE.md` 高于个人记忆；过期或关联文件已删卡片标 `Stale` 降权。
  - 中央同步走 `GET/PUT /v2/projects/{project_id}/brain`（仅 `owner`，强制 `If-Match` 乐观锁版本号），基于语义摘要忽略元数据抖动，真冲突写入本地待审队列不覆盖原卡。
- **任务冻结知识与预算（`bean_v2_notes` / [workflow_knowledge.go](../../internal/store/postgres/workflow_knowledge.go)）**：
  - 批准方案时冻结每层（`title` / `summary` / `full`）SHA-256；默认字节预算 8192 字节，重复读取同样扣减。
  - **超预算直接拒绝报错，严禁硬截断规则文本**，防止后半句例外条件被截断导致语义反转。

## 4. `qbase` Vault 与 MCP 工具桥安全边界

- **`qbase`（[vault_unix.go](../../internal/qbase/vault_unix.go)）**：仅接受绝对路径，全程 `openat` + `O_NOFOLLOW` + `st.Nlink == 1` 防符号链接与硬链接逃逸，检查 `(Dev, Ino)` 防源目标物理重叠，导出采用独占创建防覆盖。
- **MCP 工具桥（[server.go](../../internal/mcp/server.go)）**：仅暴露受控检索、起草、版本读取与幂等派工工具；**严禁暴露方案批准与交付签收工具**，全部鉴权与状态校验留在控制面。
