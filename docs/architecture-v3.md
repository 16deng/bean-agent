# BeanAgent v3 架构设计总纲

> **定位**：面向个人与极客开发者的 **Terminal-First 多机无人值守异步 Agent 调度平台**。
> **目标体验**：平时是永不断线的原生 Codex / Claude Code 终端（零仪式感、即兴直干）；忙时一键升格为多机无人值守的多 Agent 协作团队（合盖照跑、只看干净 Inbox、卡住一键 SSH 接管远端真终端、完工看 Diff 单键安全落盘）。

## 1. 四条架构铁律

后续所有功能设计、代码重构与 PR 评审均以以下四条为不可突破的基准：

1. **三角色解耦与历史止血**：打归档 tag 后，从主干彻底清理 `v1` 单项目路由/旧表、6 个旧原型包及 3 个专用协议包装二进制，收束为 `bean`（轻客户端）、`bean-server`（控制面 + PostgreSQL）、`bean-worker`（跨机执行器）三个职责单一的二进制。
2. **体验优先推进**：先立住日常默认入口，让开发者当天就能用 `bean` 替代裸跑 `codex`/`claude`；再在真实高频使用中逐步挂载多机接管、Inbox、运行中纠偏、PR 闭环与知识库沉淀。
3. **跨机接管走 SSH 直连（参考 Herdr）**：`bean-server` 仅维护机器与会话坐标；人工介入远端 `blocked` 任务时，客户端直接通过本机 SSH 附着远端 `bean-worker` 的真实 PTY，零公网端口暴露、零额外流控鉴权协议。
4. **`qbase` 插件化**：保留 `QBASE-02`/`QBASE-03` 的双向安全能力，但降级为工作台的可选知识插件（在 `~/.bean/profile.json` 一次绑定 vault 后支持无感导入与归档），绝不增加主流程的冷启动门槛。

## 2. 三角色架构与仓库模块边界

| 角色二进制 | 核心职责 | 保留与整合的内部模块 | 依赖与部署特征 |
| :--- | :--- | :--- | :--- |
| **`bean`**<br>（轻客户端） | 默认交互入口：原生真终端单兵对话、跨机 Inbox 聚合侧栏、Diff 审阅与快慢双轨签收、SSH 远端 PTY 接管、`qbase` 可选插件 | `internal/client`、`internal/mux`（双栏 TUI + SGR 鼠标 + Attach）、`internal/qbase`（客户端调用） | **零 PostgreSQL / `pgx/v5` 依赖**；凭据与配置统一存 `~/.bean/profile.json`（`0600`），通过 `bean login` 一次配对 |
| **`bean-server`**<br>（常驻控制面） | 唯一事实源：多项目 DAG 依赖调度、租约心跳、6 类决策 Inbox、行锁纠偏、PR 聚合推进、模型/强度元数据、SHA-256 审计链 | `internal/control`（仅 `v2`）、`internal/store/postgres`（仅 `v2` + 新表）、`internal/domain`（瘦身版） | 常在线单机或本机常驻（`systemd --user` / `launchd`），独占 PostgreSQL 连接 |
| **`bean-worker`**<br>（跨机执行器） | 多机无人值守抢单：独立 Git worktree、Headless PTY 托管原生 CLI、Herdr 级状态感知、无网络沙箱检查、本地 Outbox 断线补交 | `internal/workerengine`、`internal/outbox`、`internal/project`、`internal/mux`（Headless PTY + `detect.go`） | 部署在任意算力机，零协议包装直接运行 `claude`/`codex` 等原生 CLI |

### 明确的清理范围（打归档 tag 后移除）

- **移除的旧原型包**：`internal/workbench`、`internal/terminal`、`internal/live`、`internal/fixture`、`internal/followlocal`、`examples/ledger`、`docs/references/aw-v1.3/`。
- **移除的硬编码包装二进制**：`cmd/bean-antigravity-main`、`cmd/bean-antigravity-review`、`cmd/bean-codebuddy-worker`（改由 `bean-worker` 的 Headless PTY 通用托管）。
- **移除的旧协议层**：`internal/control` 与 `internal/store/postgres` 中的 `v1` 单项目 `ledger` 路由及旧表；`internal/workspace` 中重复的离线单机 JSON 状态机与旧纯文本 TUI（`desk_*.go`），仅保留其 worktree、Bubblewrap 检查与补丁应用等纯执行库。

## 3. 核心能力设计摘要

### 3.1 单兵直干与多 Agent 协作的无缝升降维

- **轻用（单兵模式）**：任意仓库执行 `bean` 直接进入托管于 PTY 的原生 Codex / Claude Code 终端，完整保留原生 `/model`、流式输出、MCP 与本地工具，零审批与仪式感。
- **重用（多 Agent 异步协作）**：在主会话聊清需求后，一键升格为 `v2` 任务或 DAG 流水线，支持异构 CLI 混编分工（如 `codex` 写后端、`claude` 写前端或独立审查）；上游验收通过的 `bean_v2_work_notes` 与 `upstream_deliveries` 自动接力给下游，消除人工复制上下文。

### 3.2 关键节点 Inbox（强一致减噪）

常规过程输出留在任务详情，Inbox 仅接收需要人工拍板的 **6 类决策事件**，业务状态变更与 `inbox_items` 必须在同一 PostgreSQL 事务内提交：

| 事件类型 | 触发条件 | `dedupe_key` 范式 |
| :--- | :--- | :--- |
| `approval_required` | 新方案待批，或运行中纠偏越权触发拦截 | `approval:<issue_id>:<plan_hash>` |
| `agent_blocked` | 远端 PTY 检测到权限确认/提问等待人工介入 | `blocked:<run_id>:<attempt>` |
| `awaiting_accept` | 后台任务通过检查，待审阅 Diff 并签收落盘 | `accept:<issue_id>:<delivery_id>` |
| `review_failed` | 独立 Review Agent 结论为 Reject | `review_fail:<issue_id>:<rev>` |
| `run_failed` | Run 超时、心跳失联或执行异常 | `run_fail:<run_id>` |
| `pr_attention` | 关联 PR 出现 CI 失败或合并冲突 | `ci_fail:<pr>:<head_sha>` |

- **去重与防吞复发**：表结构包含 `project_id` 与外键约束，通过部分唯一索引 `ON inbox_items (dedupe_key) WHERE status IN ('open', 'snoozed')` 防止刷屏，同时允许旧条目 `resolved` 后因新 `head_sha` 或新 `plan_hash` 重新建单。
- **Smart Snooze**：条目在 `snoozed_until` 前静默；若同 Issue 发生失败、被 `@` 提及、重新指派或前置任务完成，同事务直接唤醒回 `open`。

### 3.3 Headless PTY 状态感知与运行中纠偏（`run_steers`）

- **状态识别（移植 Herdr 机制）**：在 `internal/mux` 增加屏幕 `ContentSeq()` 与底部纯文本切片，按优先级匹配 OSC 标题与语义区域（分割线后、提示符前后、底部 N 行），识别 Claude Code / Codex 的 `working`、`blocked`、`idle`，配合 **3 次 / 700ms 防抖**消除闪烁；非焦点会话从 `working` 稳定落回 `idle` 且未读时渲染为 `done`。
- **行锁上限与 Fail-Open**：Agent 发起纠偏设单 Run 上限（默认 10 条），事务内先 `SELECT run_id FROM bean_v2_runs WHERE run_id = $1 FOR UPDATE` 锁父行再计数写入；当目标 Run 已结束、触达上限、人工正在 attach 或终端处于 `blocked` 等不可安全输入态时，自动降级为 `fallback_queued`。
- **诚实语义与防重注**：写入 PTY 前先落本地 Outbox 意图日志（`writing`），写入完成后标为 `written_to_pty`（绝不虚标 `consumed`）；崩溃重启发现 `writing` 态按“状态不明”上报而不重注字节。

### 3.4 模型与思考强度分级（`model` & `reasoning_effort`）

- 在 `bean_v2_issues`（期望配置）与 `bean_v2_runs`（实际生效快照）增加 `model` 与 `reasoning_effort`（枚举：`low` / `medium` / `high` / `max`，均允许 `NULL` 继承默认），并纳入 `request_payload_sha256` 幂等计算。
- `HarnessProfile` 通过声明式字段将统一档位翻译为原生参数：Claude Code 映射为 `--effort <val>`，Codex 映射为 `-c model_reasoning_effort=<val>`（`max` 映射为 `xhigh`）；不支持思考强度的 CLI 自动 Fail-Open 忽略并如实留空回执字段。

### 3.5 快慢双轨交付、PR 闭环与 `qbase` 插件

- **快慢双轨**：底层始终保留 Git worktree 隔离、无网络 Bubblewrap 检查、写前并发手改冲突检测（自动切新分支绝不覆盖手改）与 SHA-256 校验。默认 `fast` 模式下，小改动看 Diff 按一次 `y` 即完成签收、Apply 与下游释放；越界改动或命中敏感目录自动升 `strict` 轨走独立审查。
- **PR 自动关联（`issue_prs`）**：默认采用 GitHub API `ETag` / `If-Modified-Since` 条件轮询（可选扩展 Webhook HMAC + `delivery_id` 幂等）；仅从分支名（`bean/<ISSUE_ID>-...`）、PR 标题或关闭关键词提取 Issue ID；更新条件包含 `WHERE EXCLUDED.source_updated_at >= issue_prs.source_updated_at AND issue_prs.state <> 'merged'` 防止秒级同时间戳乱序回退；排除 `closed` 且未合入的废弃 PR 后，全部 PR 合入自动推进至待签收/完成。
- **`qbase` 可选插件**：在 `~/.bean/profile.json` 绑定 `vault` 与 `project_dir`（凭据绝不从 vault 读取）；签收完成后自动或单键归档工作记录；导入资料时自动按 Markdown 标题/空行切分为合法 UTF-8 字节区间（≤ 8192 字节）供勾选，彻底隐藏 `--start`/`--end` 与版本号参数。

## 4. 四阶段演进路线（体验优先）

| 阶段 | 核心目标 | 关键交付内容 | 阶段验收标准（Dogfooding） |
| :--- | :--- | :--- | :--- |
| **Stage 1**<br>立住默认入口 | 让 `bean` 当天即可替代裸 `codex` | 打归档 tag 并清理 `v1` 与旧包；拆出 `bean` / `bean-server` / `bean-worker`；落地 `~/.bean/profile.json`、`bean login`、`bean doctor` 与 CLI 自动探测 | `bean` 零依赖 `pgx/v5`；任意仓库敲 `bean` 秒进原生 Codex/Claude 真终端，零手写 JSON 与 `BEAN_TOKEN`；`v2` 核心单测全绿 |
| **Stage 2**<br>多机真终端与接管 | 手感对齐 Herdr | `bean-worker` 融合 Headless PTY + `detect.go`（Herdr 规则与防抖），心跳上报状态与 SSH 坐标；`bean` 补齐 SGR 鼠标、终端通知与一键 SSH 接管 | 远端权限弹窗 2 秒内上报 `blocked`；本机点击侧栏一键 SSH 接管放行，断开客户端后远端继续跑完并走 Outbox 补交 |
| **Stage 3**<br>Inbox 与多 Agent 协作 | 编排能力对齐 Multica | 落地 `inbox_items`（6 类决策白名单 + Smart Snooze）驱动左侧栏；落地 `model`/`reasoning_effort` 与 `run_steers`（行锁上限 + Fail-Open + WAL 防重） | 9+5 并发纠偏严格放行 1 条、降级 4 条；写 PTY 后崩溃重启不重注字节；多 Agent 按 DAG 异构混编并自动接力工作笔记 |
| **Stage 4**<br>交付、PR 与知识闭环 | 安全与沉淀超越两者 | 落地快慢双轨一步 Apply 与自动升轨；落地 `issue_prs`（ETag + 不可逆防乱序）；接入 `qbase` 可选插件（自动归档 + 章节切块导入）与 `systemd`/`launchd` 自启 | 乱序 `open` 不回退 `merged`；新 `head_sha` 复发 CI 失败可重建 Inbox；合盖过夜执行 2 步依赖任务，次日按 `y` 一键收货并自动触发下游 |

## 5. 长期设计护栏

- **绝不暴露底层协议细节**：任何新功能（Inbox、纠偏、PR、知识库、模型强度）都不得要求用户在日常交互中手抄 `SHA-256`、`REV`、`ATTEMPT` 或手工计算字节偏移，所有底层调试命令统一收归 `bean ctl`。
- **绝不以牺牲可靠性换取流畅**：一切体验减法只针对“多余的人工仪式与配置步骤”；worktree 隔离、Outbox 补交、手改冲突切分支、WAL 防重注与 SHA-256 校验永远作为静默底线保留。
