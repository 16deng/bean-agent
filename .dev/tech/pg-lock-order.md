# PostgreSQL 架构、锁顺序与控制面 API 地图

> 返回技术索引：[Index.md](Index.md) ｜ 现行契约：[workflow-and-inbox.md](../../docs/spec/workflow-and-inbox.md)

## 1. 嵌入式 SQL 迁移清单（`master` @ `4edb66e5` 基线 11 份 + 切片 1 新增第 12 份）

[internal/store/postgres/core.go](../../internal/store/postgres/core.go) 通过 `//go:embed *.sql` 加载全部迁移，启动时在 [migrations.go](../../internal/store/postgres/migrations.go) 的 `applyMigrations` 中先获取 `pg_advisory_xact_lock(1760123401)` 串行化迁移，并将每份 SQL 的 SHA-256 存入 `bean_migration_digests`；若已有同名迁移内容变化，直接抛 `MigrationDigestError` 拒绝启动。

| 顺序 | 迁移文件 | 核心表 / 职责 |
| :--- | :--- | :--- |
| 1 | [device_001.sql](../../internal/store/postgres/device_001.sql) | `bean_pairing_codes`、`bean_devices`（设备配对码、活跃设备唯一索引、吊销态） |
| 2 | [v2_core_001.sql](../../internal/store/postgres/v2_core_001.sql) | `bean_v2_thread`（单行主锁锚点 `id='main'` + `bound_root`）、`bean_v2_main_terms`（换主纪元）、`bean_v2_events` |
| 3 | [zzz_rd01_projects.sql](../../internal/store/postgres/zzz_rd01_projects.sql) | `bean_projects`（多项目注册表） |
| 4 | [zzz_rd02_workflow_and_memory.sql](../../internal/store/postgres/zzz_rd02_workflow_and_memory.sql) | `bean_v2_plans`、`bean_v2_issues`（8 态 + DAG `depends_on`）、`bean_v2_runs`、`bean_v2_deliveries`、`bean_v2_notes`、`bean_v2_shared_notes`、`bean_v2_work_notes`、`bean_v2_knowledge_reads` |
| 5 | [zzz_rd02_zz_review_receipts.sql](../../internal/store/postgres/zzz_rd02_zz_review_receipts.sql) | 独立审查完成回执表 |
| 6 | [zzz_rd02_zzz_execute_retry_receipts.sql](../../internal/store/postgres/zzz_rd02_zzz_execute_retry_receipts.sql) | 失联后人工核对重试执行回执表 |
| 7 | [zzz_rd02_zzzz_combination_evidence.sql](../../internal/store/postgres/zzz_rd02_zzzz_combination_evidence.sql) | 多交付组合验证证据表 |
| 8 | [zzz_rd02_zzzzz_combination_signoff.sql](../../internal/store/postgres/zzz_rd02_zzzzz_combination_signoff.sql) | 组合证据签收表 |
| 9 | [zzz_rd03_run_status.sql](../../internal/store/postgres/zzz_rd03_run_status.sql) | `bean_v2_run_status`（执行 attempt 最新 Agent 探测态、`attach_session`、PTY 行列） |
| 10 | [zzz_rd04_brain_sync.sql](../../internal/store/postgres/zzz_rd04_brain_sync.sql) | `bean_v2_brain`（按项目乐观锁 `revision` + 有界 JSONB `<= 98304` 字节） |
| 11 | [zzz_rd05_inbox.sql](../../internal/store/postgres/zzz_rd05_inbox.sql) | `inbox_items`（6 类白名单、部分唯一索引 `inbox_items_active_dedupe`、Smart Snooze 约束） |
| 12 | [zzz_rd07_agent_runtime_skills.sql](../../internal/store/postgres/zzz_rd07_agent_runtime_skills.sql) | `bean_v2_runtimes`、`bean_v2_skills`、`bean_v2_agents`、`bean_v2_agent_skills`、`bean_v2_issue_sessions`，以及 `bean_v2_plans`/`bean_v2_issues`/`bean_v2_runs`/`inbox_items` 向后兼容增量列（避开 `pr10` 占用的 `zzz_rd06_*`） |

## 2. 全局偏序锁与事务隔离铁律

BeanAgent 一次状态流转跨设备、项目、Issue、Run、Delivery 多张表维护强不变式，**不用 `SKIP LOCKED`**，而是通过**全局严格偏序锁**防死锁：

1. **线程/设备层（如涉及换主或设备吊销）**：`SELECT ... FROM bean_v2_thread WHERE id='main' FOR UPDATE`（[core.go](../../internal/store/postgres/core.go) `lockThread` / [device.go](../../internal/store/postgres/device.go)）。
2. **Runtime / Skill / Agent 层（切片 1 扩展）**：按 `bean_v2_thread` → `bean_v2_runtimes(runtime_id 升序)` → `bean_v2_skills(skill_id 升序)` → `bean_v2_agents(agent_id 升序)` → `bean_projects(project_id)` 加锁；Skill 更新先锁 Skill 再按 `agent_id` 升序锁绑定 Agent 级联刷新 `config_sha256`，Agent 写入先锁 Runtime 与全部目标 Skill（升序）再写 Agent 与 `bean_v2_agent_skills`（[runtime.go](../../internal/store/postgres/runtime.go)、[skill.go](../../internal/store/postgres/skill.go)、[agent.go](../../internal/store/postgres/agent.go)）。
3. **项目层**：`SELECT project_id FROM bean_projects WHERE project_id=$1 FOR UPDATE`（[workflow_plan.go](../../internal/store/postgres/workflow_plan.go) `lockWorkflowProject`）。
4. **计划 / 任务 / 执行 / 交付层**：`FOR UPDATE OF i, r` 或 `FOR UPDATE OF i, r, d`（如 [workflow_claim.go](../../internal/store/postgres/workflow_claim.go)、[workflow_completion.go](../../internal/store/postgres/workflow_completion.go)、[workflow_accept.go](../../internal/store/postgres/workflow_accept.go)、[workflow_loss.go](../../internal/store/postgres/workflow_loss.go)）。
5. **只读固定上游快照**：对上游交付或共享笔记加 `FOR SHARE`（如 [workflow_run.go](../../internal/store/postgres/workflow_run.go) 冻结 `upstream_deliveries_json`、[workflow_knowledge.go](../../internal/store/postgres/workflow_knowledge.go) 核对共享笔记）。

**事务隔离选择**：
- 写事务统一使用 `pgx.ReadCommitted`，确保等锁唤醒后立刻读取刚刚提交的最新状态（如刚被吊销的设备、刚被替换的方案），避免 `RepeatableRead` 下大面积序列化冲突。
- 只读查询（如读取方案快照）可使用 `RepeatableRead + ReadOnly`。

## 3. 控制面 HTTP 路由总表（[internal/control/http.go](../../internal/control/http.go)）

所有路由通过 `h.route(status, workerOnly, fn)` 强制区分角色：`workerOnly=false`（`h.auth`）仅允许 `owner`/`main` 令牌；`workerOnly=true` 仅允许 `worker` 令牌或 `Device <ticket>` 票据；请求体统一使用 `limitedInput`（默认上限 16 KiB，`DisallowUnknownFields`）。

| 领域 | 路由 | 角色 | 处理器文件 |
| :--- | :--- | :--- | :--- |
| 项目注册 | `POST /v1/projects`（仅 owner）· `GET /v1/projects/{id}/registration`（仅 owner）· `GET /v1/projects` · `GET /v1/projects/{id}` | owner / owner,main | [project.go](../../internal/control/project.go) |
| 设备配对 | `POST /v1/pairings` · `POST /v1/devices/{id}/revoke` · `POST /v1/pairings/redeem`（免令牌） | owner（redeem 免令牌） | [device.go](../../internal/control/device.go) |
| 主会话交接 | `GET /v2/main`（owner/main）· `POST /v2/main`（仅 owner） | owner / owner,main | [main_handoff.go](../../internal/control/main_handoff.go) |
| 方案与组合签收 | `POST /v2/projects/{project_id}/plans`（owner/main）· `GET .../plans/{revision}`（owner/main）· `POST .../plans/{revision}/approve`（仅 owner）· `POST .../combination-evidence/{evidence_digest}/accept`（仅 owner） | owner / owner,main | [workflow_plan.go](../../internal/control/workflow_plan.go) · [workflow_combination_accept.go](../../internal/control/workflow_combination_accept.go) |
| 派工 / 审查 / 返工 | `PUT .../issues/{issue_key}/run-requests/{key}` · `.../review-requests/{key}` · `.../rework-requests/{key}` | owner/main | [workflow_run.go](../../internal/control/workflow_run.go) |
| 会话状态总览 | `GET /v2/projects/{project_id}/sessions` | owner | [workflow_status.go](../../internal/control/workflow_status.go) |
| 交付与签收 | `GET .../deliveries/{delivery_id}`（owner/main）· `GET .../work-note`（owner/main）· `POST .../accept`（owner/main）· `PUT .../attempts/{attempt}/execute-retry`（仅 owner） | owner / owner,main | [workflow_delivery.go](../../internal/control/workflow_delivery.go) · [workflow_work_note.go](../../internal/control/workflow_work_note.go) · [workflow_execute_retry.go](../../internal/control/workflow_execute_retry.go) |
| Worker 执行闭环 | `POST .../eligible-runs` · `PUT .../runs/{run_id}/claim` · `PUT .../start` · `PUT .../heartbeat` · `POST .../execute-input-manifest` · `POST .../execute-upstream-patches` · `POST .../knowledge-reads` · `PUT .../completion-requests/{key}` | worker / Device | [workflow_eligible_runs.go](../../internal/control/workflow_eligible_runs.go) · [workflow_claim.go](../../internal/control/workflow_claim.go) · [workflow_start.go](../../internal/control/workflow_start.go) · [workflow_upstream_patches.go](../../internal/control/workflow_upstream_patches.go) · [workflow_completion.go](../../internal/control/workflow_completion.go) · [workflow_knowledge.go](../../internal/control/workflow_knowledge.go) |
| Worker 审查闭环 | `PUT .../review-claim` · `PUT .../review-start` · `PUT .../review-heartbeat` · `PUT .../review-completion-requests/{key}` | worker / Device | [workflow_review_claim.go](../../internal/control/workflow_review_claim.go) · [workflow_completion.go](../../internal/control/workflow_completion.go) |
| 项目笔记与 qbase | `PUT .../notes/{alias}`（仅 owner）· `PUT .../notes/{alias}/qbase-import`（仅 owner）· `GET .../notes/{alias}/versions/{version}`（仅 owner）· `GET .../notes`（owner/main）· `GET .../notes/{alias}/versions/{version}/qbase-source`（owner/main） | owner / owner,main | [workflow_notes.go](../../internal/control/workflow_notes.go) |
| 中央 Brain 同步 | `GET /v2/projects/{project_id}/brain` · `PUT /v2/projects/{project_id}/brain`（要求 `If-Match` 整数版本号） | owner | [brain.go](../../internal/control/brain.go) |
| 6 类决策 Inbox | `POST .../inbox` · `GET .../inbox` · `POST .../inbox/wake` · `POST .../inbox/{item_id}/snooze` · `POST .../inbox/{item_id}/resolve` | owner/main | [inbox.go](../../internal/control/inbox.go) |
| Runtime / Skill / Agent | `PUT /v2/runtimes/{runtime_id}`（仅 Device 票据）· `PATCH /v2/runtimes/{runtime_id}/status`（仅 owner）· `GET /v2/runtimes` · `PUT/DELETE /v2/skills/{skill_id}`（仅 owner）· `GET /v2/skills` · `GET /v2/skills/{skill_id}` · `PUT/DELETE /v2/agents/{agent_id}`（仅 owner）· `GET /v2/agents` · `GET /v2/agents/{agent_id}` | Device / owner / owner,main | [agent_runtime.go](../../internal/control/agent_runtime.go) |

## 4. 决策 Inbox 同事务联动现状（重要缺口）

[internal/store/postgres/inbox.go](../../internal/store/postgres/inbox.go) 提供了 `createInboxItemTx`、`wakeInboxItemsForIssueTx`、`wakeDependentInboxItemsTx`。

- **已接入同事务自动建单 / 唤醒（源码核对）**：
  - [workflow_completion.go](../../internal/store/postgres/workflow_completion.go)：执行失败建 `run_failed` 并唤醒同 Issue 静默项；无独立 Reviewer 且执行通过直接进入 `awaiting_accept` 时建 `awaiting_accept` 并唤醒依赖下游的静默项。
  - [workflow_heartbeat.go](../../internal/store/postgres/workflow_heartbeat.go)：心跳上报 `agent_state='blocked'` 时建 `agent_blocked`。
  - [workflow_review_completion.go](../../internal/store/postgres/workflow_review_completion.go)：审查拒绝建 `review_failed` 并唤醒同 Issue 静默项。
- **尚未接入的自动触发（缺口）**：
  - [workflow_review_completion.go](../../internal/store/postgres/workflow_review_completion.go)：配置了独立 Reviewer 且审查通过转 `awaiting_accept` 时，尚未同事务写入 `awaiting_accept` Inbox。
  - [workflow_plan.go](../../internal/store/postgres/workflow_plan.go)：起草待批方案尚未同事务写入 `approval_required`。
  - [workflow_loss.go](../../internal/store/postgres/workflow_loss.go)：心跳失联转 `needs_check` 尚未同事务写入 `run_failed`。
  - `pr_attention`：依赖 Stage 4 `issue_prs`，尚未实现。
