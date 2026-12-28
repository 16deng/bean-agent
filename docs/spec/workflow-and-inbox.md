# V2 工作流状态机与 6 类决策 Inbox 契约

> 返回 Spec 索引：[README.md](README.md) ｜ 源码地图：[pg-lock-order.md](../../.dev/tech/pg-lock-order.md)

## 1. 方案冻结与防 TOCTOU 不变量

- 方案（`bean_v2_plans`）由 `owner` 或 `main` 起草，仅允许 `owner` 批准；数据库通过部分唯一索引 `bean_v2_plans_one_approved ON bean_v2_plans(project_id) WHERE status = 'approved'` 保证同一项目同时至多有一份生效方案（[zzz_rd02_workflow_and_memory.sql](../../internal/store/postgres/zzz_rd02_workflow_and_memory.sql)）。
- 批准操作必须绑定确切的 `(revision, digest)`（规范化 JSON 的 SHA-256 摘要，冻结基线提交、可写路径白名单 `write_paths`、命令参数数组 `checks_resolved`、依赖关系 `depends_on`、签收/审查角色与所选项目笔记版本）。
- 全链路（派工、认领、开工、心跳、交付、审查、签收）均核对版本与摘要，失配返回 `409`，绝不静默回退“最新版”。

## 2. Issue / Run / Delivery 状态机与防越权规则

- **Issue 8 态**：`pending` → `ready` → `running` → `in_review` / `rework` / `awaiting_accept` → `accepted`；失联或异常转 `needs_check`。
- **Run 6 态**：`queued` → `claimed` → `running` → `completed` / `failed` / `needs_check`；按 `(issue_id, idempotency_key)` 保证并发同键重放幂等，同键异负载返回 `409 KeyConflict`。
- **上游冻结与 DAG 释放**：派工时对上游已签收交付加 `FOR SHARE` 并将版本与哈希冻结进 `upstream_deliveries_json`；签收同一事务内原子解锁所有依赖已满足的下游 Issue。
- **独立审查强约束**：数据库复合外键绑定审查 Run 与目标 `(delivery_id, delivery_digest)`；签收校验执行设备与审查设备独立，杜绝自审自签与旧审查签新版。
- **失联与迟到归档**：[workflow_loss.go](../../internal/store/postgres/workflow_loss.go) 扫描心跳超时 Run 并加锁复核后转 `needs_check`，绝不盲目自动重跑写操作；已被替代的旧 Attempt 复活提交交付时返回 `409` 并归档留证，绝不覆盖新结果。

## 3. PostgreSQL 并发与持久化红线

- 写事务统一采用 `ReadCommitted` 并严格遵循全局偏序锁：`bean_v2_thread` → `bean_projects` → `bean_v2_issues / bean_v2_runs / bean_v2_deliveries`。
- 嵌入式 SQL 迁移在启动时按字典序执行并校验 `bean_migration_digests`；严禁修改已登记历史 SQL 文件的内容。

## 4. 6 类决策 Inbox 契约（[zzz_rd05_inbox.sql](../../internal/store/postgres/zzz_rd05_inbox.sql) · [inbox.go](../../internal/store/postgres/inbox.go)）

常规执行日志不入 Inbox，Inbox 仅接收需要人类决策的 6 类事件，且必须与对应业务状态变更在同一 PostgreSQL 事务内提交：

| `kind` | 触发语义 | 去重与唤醒规则 | 当前实现状态（`4edb66e5`） |
| :--- | :--- | :--- | :--- |
| `approval_required` | 新方案待批或越权拦截 | 活跃部分唯一索引 `ON inbox_items (dedupe_key) WHERE status IN ('open','snoozed')`；旧条目 `resolved` 后新版本可重建 | API 与表就绪；`workflow_plan.go` 自动建单待补 |
| `agent_blocked` | 远端 PTY 探测到阻塞待介入 | 同上 | 已接入 `workflow_heartbeat.go` 同事务建单 |
| `awaiting_accept` | 执行通过或独立审查通过待签收 | 同上；并唤醒依赖下游的静默条目 | 无 Reviewer 路径已接入 `workflow_completion.go`；独立审查通过后的 `workflow_review_completion.go` 建单待补 |
| `review_failed` | 独立审查拒绝 | 同上；并唤醒同 Issue 静默条目 | 已接入 `workflow_review_completion.go` 同事务建单 |
| `run_failed` | 执行失败或心跳失联 | 同上；并唤醒同 Issue 静默条目 | 完成失败已接入 `workflow_completion.go`；失联扫描 `workflow_loss.go` 待补 |
| `pr_attention` | 关联 PR CI 失败或冲突 | 同上 | 待 Stage 4 `issue_prs` 落地 |

- **Smart Snooze**：`status='snoozed'` 时必须有非空 `snoozed_until`；到期或同 Issue 出现失败 / 唤醒请求 / 上游完成时，同事务自动重开为 `open`。
- **待对接缺口**：控制面 API 与 `internal/client/inbox.go` 已就绪，尚未接入 `bean` 前端展示，跟踪见 [docs/backlog.md](../backlog.md)。
