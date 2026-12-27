# 闭环 SPEC-01：阶段 1 详细设计——Runtime、Skill、具名 Agent 与 Daemon 自动执行闭环

> 归属索引：[README.md](README.md) ｜ 路线图：[../roadmap.md](../roadmap.md) ｜ 依赖基线：`KB-01` @ `d79e41e36aba53cb1db7a51df28b8988514bcdb3`（基于 `master` @ `4edb66e582aa6fcc0c58c5bf432ea8fab32e2eb9`）
> 状态：**设计评审中（待 Owner 确认 Schema / API / 切片边界后再开工写代码）**
> 口径声明：本文严格区分「`[现有基线]` 已在 `master` 落地的表/代码」与「`[本 Spec 设计]` 拟新增的 Schema/接口/驱动」，绝不把拟建能力写为现状。

---

## 1. 问题、目标与边界

### 1.1 要解决的核心问题

当前 BeanAgent 后端（`master` @ `4edb66e5`）已经具备强一致的 PostgreSQL 工作流、Outbox、心跳和知识库能力，但与目标工作方式（对齐 Multica 体验 + 用户自由编排多模型专业 Agent + 后续扩展 Personal Agent）之间存在 4 处结构断层：

1. **派工只能写抽象 `role`（岗位公海）**：`[现有基线]` [workflow_eligible_runs.go](../../internal/store/postgres/workflow_eligible_runs.go) 要求入队 Run 的 `worker_device IS NULL AND harness IS NULL`，无法明确“把这活派给我的 DeepSeek 开发 Agent 或 CodeBuddy 审核 Agent”。
2. **缺少可复用的 `Skill` 技能库与 Agent 专职化绑定**：无法给不同 Agent 永久挂载不同 `SKILL.md`（例如给审核 Agent 绑审查清单、给开发 Agent 绑 Go 规范），也缺少按 CLI 习惯自动物化 Skill 的机制。
3. **`bean-worker daemon` 尚未闭环**：`[现有基线]` [cmd/bean-worker/main.go](../../cmd/bean-worker/main.go) 的 `runDaemon` 仅定时打印 `ListEligibleRuns`，不会自动登记本机 Runtime、不会自动 `claim` 并拉起执行，也缺少内置的 **DeepSeek API** 极薄执行器与 **CodeBuddy CLI** 标准化驱动。
4. **缺少“固定模型热会话 + 防串味 + 禁原生 Orchestrator”统一治理**：需要确保底层干活 Agent 既能**同 Issue 内快速热续聊**、又能**配置/Skill 变更后自动失效防过时（避开 Multica `#8070`）**、**跨 Issue 默认干净上下文防 Token 爆炸（避开 Multica `#11311`）**，且禁用底层 CLI 自己的子编排器。

### 1.2 本阶段明确要做（阶段 1 范围）

- **数据层与控制面**：新增 `Runtime`、`Skill`、`Agent`、`Agent-Skill 绑定` 与 `Issue Session` 持久化模型及 HTTP API；在完全兼容既有 `bean_v2_plans` / `bean_v2_issues` / `bean_v2_runs` 的前提下，增加 Issue 点名指派 `assigned_agent_id`、`approval_mode`（`fast`/`strict`）与定向认领接口。
- **Worker Daemon 自动闭环**：将 `bean-worker daemon` 升级为真正的后台执行守护进程（自动发现/上报本机 Runtime → 定时心跳 → 定向拉取指派给本机 Agent 的 Run → 独立 Git worktree + Skill 物化不污染 `git diff` + 预取上下文与项目知识库 → 执行 + 30s 心跳 + 沙箱检查 + 本地原子 Outbox 写回）。
- **首批执行驱动**：实现并验收两类主力干活驱动——**`deepseek_api`（内置极薄 Go Tool-Calling 执行器）** 与 **`codebuddy`（CodeBuddy CLI 无头适配）**，并在统一 `Driver` 接口下兼容现有 **`codex`**（AppServer）与 **`claude` / `agy` / `custom`**。
- **Inbox 漏触发补齐**：顺手补全 `workflow_plan.go`（`approval_required`）、`workflow_loss.go`（失联 `run_failed`）与 `workflow_review_completion.go`（独立审查通过转 `awaiting_accept`）的同事务 `inbox_items` 建单。

### 1.3 本阶段明确不做（及重开条件）

- **不做 Web 前端界面**：Web 工作台归阶段 2（另建 `docs/planning/web-workbench-mvp.md`），本阶段仅冻结供 Web 与 CLI 共用的 HTTP JSON 契约，并确保 `bean ctl` 与集成测试可完整驱动。
- **不做 Personal Agent 对话界面**：本阶段仅在 `bean_v2_agents` 中预留 `scope`（`project` / `global`）与 `allow_dispatch_subissues` 能力位，顶层助理交互归阶段 3。
- **不做 `internal/mux` TUI 渲染重写与 `issue_prs` PR 轮询**：分别保持独立窄闭环，不与本阶段耦合。
- **不改写已有 11 份历史 SQL 迁移文件**：严格遵守 [pg-lock-order.md](../../.dev/tech/pg-lock-order.md) 迁移摘要不可变铁律，全部通过新 SQL 文件增量演进。

---

## 2. 核心领域模型与 PostgreSQL Schema 草案

> 注：`[现有基线]` `master` @ `4edb66e5` 已有 11 份迁移（至 `zzz_rd05_inbox.sql`），在途分支 `pr10/stage3-steers` 占用 `zzz_rd06_*`。为避免叠层编号撞车，本阶段新迁移命名待合入顺序确定后采用顺延序号（暂以 `zzz_rd07_agent_runtime_skills.sql` 示意）。

### 2.1 实体关系全景

```mermaid
flowchart LR
    Dev["bean_devices\n(已配对设备)"] -->|"1:N"| RT["bean_v2_runtimes\n(设备 + 驱动类型 + 能力 + 在线心跳)"]
    RT -->|"1:N 强绑定"| AG["bean_v2_agents\n(具名员工 · 固定模型/思考强度\n禁原生编排 · 会话策略 · config_sha256)"]
    SK["bean_v2_skills\n(SKILL.md 技能包 · content_sha256)"] <-->|"M:N 有序挂载"| AG
    Proj["bean_projects\n(项目 · 挂知识库)"] -->|"1:N"| Issue["bean_v2_issues\n(父子任务 parent_issue_key\ndepends_on · assigned_agent_id)"]
    AG -->|"点名指派"| Issue
    Issue -->|"1:N"| Run["bean_v2_runs\n(执行快照 · model/config_sha256)"]
    Issue <-->|"按 (issue, agent) 保鲜"| Sess["bean_v2_issue_sessions\n(native_session_id + config_sha256)"]
```

### 2.2 新增表结构草案（`[本 Spec 设计]`）

```sql
-- 1. Runtime：某台已配对设备上的一个具体可执行引擎
CREATE TABLE bean_v2_runtimes (
    runtime_id text PRIMARY KEY CHECK (runtime_id ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    device text NOT NULL CHECK (device ~ '^[A-Za-z0-9_-]{1,96}$'),
    driver text NOT NULL CHECK (driver IN (
        'deepseek_api', 'codebuddy', 'codex', 'claude', 'agy', 'custom'
    )),
    display_name text NOT NULL CHECK (char_length(display_name) <= 128 AND char_length(btrim(display_name)) > 0),
    -- 仅存非敏感执行参数（命令路径、默认只读标志等）；API Key / Token 严禁入库，仅由 Worker 本机环境变量持有
    config_json jsonb NOT NULL DEFAULT '{}' CHECK (
        jsonb_typeof(config_json) = 'object' AND pg_column_size(config_json) <= 16384
    ),
    -- 能力声明：支持模型列表、是否支持硬禁用原生编排（hard/tool_filter/soft）、是否支持热会话/解耦线程
    capabilities_json jsonb NOT NULL DEFAULT '{}' CHECK (
        jsonb_typeof(capabilities_json) = 'object' AND pg_column_size(capabilities_json) <= 16384
    ),
    orchestrator_disable_level text NOT NULL CHECK (
        orchestrator_disable_level IN ('hard', 'tool_filter', 'soft')
    ),
    status text NOT NULL DEFAULT 'online' CHECK (status IN ('online', 'offline', 'disabled')),
    last_seen_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX bean_v2_runtimes_device_idx ON bean_v2_runtimes (device, status);

-- 2. Skill：平台级可复用专业技能包（SKILL.md + 可选受限参考文件）
CREATE TABLE bean_v2_skills (
    skill_id text PRIMARY KEY CHECK (skill_id ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    name text NOT NULL CHECK (char_length(name) <= 128 AND char_length(btrim(name)) > 0),
    description text NOT NULL DEFAULT '' CHECK (char_length(description) <= 500),
    -- PostgreSQL text 类型本身禁止 NUL(0x00) 字节，Go 领域层同步显式拒绝 NUL
    skill_md text NOT NULL CHECK (octet_length(skill_md) BETWEEN 1 AND 65536),
    -- 可选附属只读参考文件（相对路径 -> UTF-8 文本，总上限 512 KiB，拒绝绝对路径与 ..）
    files_json jsonb NOT NULL DEFAULT '{}' CHECK (
        jsonb_typeof(files_json) = 'object' AND pg_column_size(files_json) <= 524288
    ),
    content_sha256 text NOT NULL CHECK (content_sha256 ~ '^[0-9a-f]{64}$'),
    revision int NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_by text NOT NULL CHECK (created_by = 'owner'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- 3. Agent：用户在工作台配置的具名专职员工（强绑定唯一 Runtime）
CREATE TABLE bean_v2_agents (
    agent_id text PRIMARY KEY CHECK (agent_id ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    display_name text NOT NULL CHECK (char_length(display_name) <= 128 AND char_length(btrim(display_name)) > 0),
    scope text NOT NULL DEFAULT 'project' CHECK (scope IN ('project', 'global')),
    -- scope='project' 时可限定默认归属项目（NULL 表示跨项目可指派）；scope='global' 为阶段 3 Personal Agent 预留
    project_id text REFERENCES bean_projects(project_id) ON DELETE CASCADE,
    runtime_id text NOT NULL REFERENCES bean_v2_runtimes(runtime_id),
    model text NOT NULL CHECK (char_length(model) <= 128 AND char_length(btrim(model)) > 0),
    reasoning_effort text CHECK (reasoning_effort IN ('low', 'medium', 'high', 'max')),
    system_prompt text NOT NULL DEFAULT '' CHECK (octet_length(system_prompt) <= 32768),
    disable_native_orchestrator boolean NOT NULL DEFAULT true,
    allow_dispatch_subissues boolean NOT NULL DEFAULT false,
    read_only boolean NOT NULL DEFAULT false,
    -- per_issue_warm: 同 Issue 内热续聊、换新 Issue 干净上下文（干活 Agent 推荐默认）
    -- fresh_per_run:  每次 Run 强制新上下文（短审查/路由推荐）
    -- long_lived:     跨任务长会话（仅限动脑主控 / Personal Agent）
    session_policy text NOT NULL DEFAULT 'per_issue_warm' CHECK (
        session_policy IN ('per_issue_warm', 'fresh_per_run', 'long_lived')
    ),
    -- 规范化计算 (runtime_id, model, reasoning_effort, system_prompt, flags, 按 position 有序的 [(skill_id, content_sha256)])
    -- 任一字段或挂载顺序变更即刷新 config_sha256，用于 Freshness Gate 自动作废过时热会话
    config_sha256 text NOT NULL CHECK (config_sha256 ~ '^[0-9a-f]{64}$'),
    enabled boolean NOT NULL DEFAULT true,
    created_by text NOT NULL CHECK (created_by = 'owner'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK (scope <> 'global' OR project_id IS NULL),
    CHECK (NOT (read_only AND allow_dispatch_subissues))
);

CREATE INDEX bean_v2_agents_runtime_idx ON bean_v2_agents (runtime_id) WHERE enabled;

-- 4. Agent <-> Skill 有序挂载表
CREATE TABLE bean_v2_agent_skills (
    agent_id text NOT NULL REFERENCES bean_v2_agents(agent_id) ON DELETE CASCADE,
    skill_id text NOT NULL REFERENCES bean_v2_skills(skill_id) ON DELETE RESTRICT,
    position int NOT NULL CHECK (position >= 0),
    PRIMARY KEY (agent_id, skill_id),
    UNIQUE (agent_id, position)
);

-- 5. 同 Issue 热会话记录（支持 Freshness Gate，规避 Multica #8070 与 #11311）
CREATE TABLE bean_v2_issue_sessions (
    project_id text NOT NULL,
    issue_id text NOT NULL,
    agent_id text NOT NULL REFERENCES bean_v2_agents(agent_id) ON DELETE CASCADE,
    runtime_id text NOT NULL REFERENCES bean_v2_runtimes(runtime_id),
    native_session_id text NOT NULL CHECK (char_length(native_session_id) <= 256 AND char_length(btrim(native_session_id)) > 0),
    config_sha256 text NOT NULL CHECK (config_sha256 ~ '^[0-9a-f]{64}$'),
    turn_count int NOT NULL DEFAULT 1 CHECK (turn_count >= 1),
    last_used_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (issue_id, agent_id),
    FOREIGN KEY (project_id, issue_id) REFERENCES bean_v2_issues(project_id, issue_id) ON DELETE CASCADE
);
```

### 2.3 对既有表的向后兼容增量（`[本 Spec 设计]`）

```sql
-- bean_v2_issues：增加点名指派与轻重审批轨（均带安全默认值，100% 兼容既有测试）
ALTER TABLE bean_v2_issues
    ADD COLUMN assigned_agent_id text REFERENCES bean_v2_agents(agent_id),
    ADD COLUMN reviewer_agent_id text REFERENCES bean_v2_agents(agent_id),
    ADD COLUMN approval_mode text NOT NULL DEFAULT 'strict' CHECK (approval_mode IN ('fast', 'strict')),
    ADD CONSTRAINT bean_v2_issues_distinct_review_agent CHECK (
        assigned_agent_id IS NULL OR reviewer_agent_id IS NULL OR assigned_agent_id <> reviewer_agent_id
    );

-- bean_v2_runs：冻结本次派工/执行实际生效的 Agent、模型、思考强度与配置指纹
ALTER TABLE bean_v2_runs
    ADD COLUMN target_agent_id text REFERENCES bean_v2_agents(agent_id),
    ADD COLUMN model_snapshot text,
    ADD COLUMN reasoning_effort_snapshot text CHECK (
        reasoning_effort_snapshot IN ('low', 'medium', 'high', 'max')
    ),
    ADD COLUMN agent_config_sha256 text CHECK (agent_config_sha256 ~ '^[0-9a-f]{64}$');

-- inbox_items：支持计划起草期（bean_v2_issues 尚未物化前）的计划级 approval_required 建单
-- 既有 FOREIGN KEY (project_id, issue_id) 采用默认 MATCH SIMPLE，issue_id 为 NULL 时不触发 Issue 外键，
-- 转由 inbox_items_plan_fk 强校验 (project_id, plan_revision) 存在于 bean_v2_plans。
-- 互斥约束确保 approval_required 精准指向单一目标（issue 或 plan），其余 5 类必绑定 issue 且无 plan_revision。
ALTER TABLE inbox_items
    ALTER COLUMN issue_id DROP NOT NULL,
    ADD COLUMN plan_revision int CHECK (plan_revision >= 1),
    ADD CONSTRAINT inbox_items_plan_fk
        FOREIGN KEY (project_id, plan_revision)
        REFERENCES bean_v2_plans(project_id, revision) ON DELETE CASCADE,
    ADD CONSTRAINT inbox_items_target_check CHECK (
        (kind = 'approval_required' AND ((issue_id IS NOT NULL) <> (plan_revision IS NOT NULL)))
        OR (kind <> 'approval_required' AND issue_id IS NOT NULL AND plan_revision IS NULL)
    );
```

**向后兼容与一致性说明**：
- **点名指派与旧 `role` 路径严格隔离**：现有 `bean_v2_issues.role` 完整保留。当 `assigned_agent_id IS NULL` 时沿用既有 `role` 匹配；当 `assigned_agent_id IS NOT NULL` 时，入队写入 `target_agent_id`，**且既有旧接口 `eligible-runs` / `claim` / `review-claim` 必须显式过滤 `r.target_agent_id IS NULL`**，防止旧 Worker 抢走点名任务。
- **配置指纹冻结时机（规避 `#8070`）**：`model_snapshot`、`reasoning_effort_snapshot` 与 `agent_config_sha256` 在 **`claim-next` 认领事务内**依据当时生效的 `bean_v2_agents` 与有序挂载的 `bean_v2_skills` 现场冻结（而不在入队时冻结），确保 Freshness Gate（`issue_sessions.config_sha256 == run.agent_config_sha256`）永远对照**本次实际下发执行的 Skill 与模型配置**，杜绝“入队后改了 Skill 却仍续旧热会话”。
- **`approval_mode` 与独立审查边界**：
  - `strict`（默认，保持与现有基线 100% 一致）：需 Owner 批方案；配置了 `reviewer_agent_id` 或 `plan.Spec.Reviewer` 时，继续强制**执行设备 ≠ 审查设备**（单机同时跑开发+审核时，为审核端配对独立 `Device` 票据即可）；
  - `fast`（阶段 1 显式语义）：仅作用于签收/审批流程控制（允许配合第 9 节确认的 `quick-issues` 跳过独立人工方案草稿审批，并保留 Worktree 隔离、无网络沙箱与冲突切分支底线；**不绕过 `strict` 方案或既有独立审查设备隔离规则**）。
- **`inbox_items` 同步兼容**：`DraftWorkflowPlan` 阶段 `bean_v2_issues` 尚未物化，切片 2 同步扩展 `domain.InboxItem` 与 `createInboxItemTx` 支持可选 `PlanRevision`；并在 `ApproveWorkflowPlan` 或方案转 `superseded` 同一事务内自动将对应计划级 `approval_required` 条目 `resolve`。

---

## 3. HTTP API 契约与全局偏序锁（`internal/control`）

沿用 [pg-lock-order.md](../../.dev/tech/pg-lock-order.md) 全部安全红线：默认 `127.0.0.1` loopback 监听、`DisallowUnknownFields` 严格反序列化、写事务统一 `ReadCommitted`。凡涉及 `skill_md` / `files_json` / `system_prompt` 的写入接口（`PUT /v2/skills/{id}`、`PUT /v2/agents/{id}`）均须使用 `limitedInput` 设置显式上限（避免受默认 16 KiB `input()` 截断）。

**扩展后的 PostgreSQL 全局偏序锁（严禁逆序加锁）**：
`bean_v2_thread` → `bean_v2_runtimes`（按 `runtime_id` 升序）→ `bean_v2_skills`（按 `skill_id` 升序）→ `bean_v2_agents`（按 `agent_id` 升序）→ `bean_projects`（按 `project_id` 升序）→ `bean_v2_issues / bean_v2_runs / bean_v2_deliveries / bean_v2_issue_sessions / inbox_items`。

| 领域 | 方法与路径 | 角色权限 | 语义、偏序锁与安全校验规则 |
| :--- | :--- | :--- | :--- |
| **Runtime 上报** | `PUT /v2/runtimes/{runtime_id}` | **仅 `Device` 票据**（拒绝 `Bearer worker` 返回 `403`） | 从 `Device` 票据提取可信 `device`（**绝不信任请求体 `device`**）并验证设备未吊销；若 `runtime_id` 已存在且归属其他设备直接返回 `403`/`409` 防劫持；若当前 `status='disabled'` 禁止心跳自动翻回 `online`（仅刷新 `last_seen_at` 与能力元数据） |
| **Runtime 管控** | `PATCH /v2/runtimes/{runtime_id}/status` · `GET /v2/runtimes` | `PATCH` 仅 owner；`GET` 为 owner/main | Owner 可显式停用/启用 Runtime（`disabled` ↔ `online`）；`GET` 列表联动检查 `bean_devices.revoked_at IS NULL` 且超过 90s 未心跳投影为 `offline` |
| **Skill 管理** | `PUT /v2/skills/{skill_id}` · `DELETE /v2/skills/{skill_id}` | 仅 owner | `limitedInput` 上限 1 MiB；校验相对路径、无 `..`、无 NUL，重算 `content_sha256` 后按全局偏序先锁 `bean_v2_skills(skill_id)` 再按 `agent_id` 升序锁绑定 Agent 级联刷新 `config_sha256`；有 Agent 绑定时 `DELETE` 返回 `409` |
| **Skill 查询** | `GET /v2/skills` · `GET /v2/skills/{skill_id}` | owner / main | 列出/查看技能包详情 |
| **Agent 管理** | `PUT /v2/agents/{agent_id}` · `DELETE /v2/agents/{agent_id}` | 仅 owner | `limitedInput` 上限 128 KiB；按全局偏序先锁 `bean_v2_runtimes(runtime_id)` → 按 `skill_id` 升序锁全部目标 `bean_v2_skills` → 写 `bean_v2_agents` 与有序 `bean_v2_agent_skills`（防止与 `PUT/DELETE /v2/skills` 形成死锁）；`read_only=true` 禁止 `allow_dispatch_subissues=true`；若被任意 Issue 或 Run 引用则 `DELETE` 返回 `409`（推荐软停用 `enabled=false`） |
| **Agent 查询** | `GET /v2/agents` · `GET /v2/agents/{agent_id}` | owner / main | 返回 Agent 配置、绑定 Runtime 在线状态与已挂载 Skill 摘要 |
| **Issue 点名指派** | `PATCH /v2/projects/{project_id}/issues/{issue_id}/assignment` | owner（阶段 1 `main` 仅限受控改派） | 仅允许在 `pending`/`ready` 且无在途活跃 Run 时改派；校验目标 Agent `enabled=true` 且 `(agent.project_id IS NULL OR agent.project_id = issue.project_id)`；阶段 1 `main` 仅在同项目 `pending`/`ready` 且无在途 Run 时可指派 `assigned_agent_id`/`reviewer_agent_id`，**严禁降级 `strict -> fast`**（按 `agent_id` 细粒度校验 `allow_dispatch_subissues` 随 Agent 级凭证绑定落地于阶段 3） |
| **定向拉单（Daemon）** | `POST /v2/runtimes/{runtime_id}/claim-next` | **仅 `Device` 票据**（拒绝 `Bearer worker` 返回 `403`） | 校验票据设备未吊销、`ticket_device == runtime.device` 且 `runtime.status='online'`；采用**两段式协议**防跨项目死锁：① 只读查询 `target_agent_id` 属于该 Runtime 的 FIFO 候选 `(project_id, run_id)` 列表；② 逐条在独立单项目事务内严格按 `bean_v2_thread` → `bean_v2_runtimes` → `bean_v2_skills` → `bean_v2_agents` → `bean_projects(project_id)` → `FOR UPDATE OF i, r` 复核（`plan.status='approved'`、最新 `attempt`、上游 `pins`、`kind='review'` 独立设备围栏），原子写入 `worker_device = device:generation`、`harness`、`model_snapshot`、`reasoning_effort_snapshot`、`agent_config_sha256` 与 `status='claimed'`；Freshness Gate 仅在 `session_policy='per_issue_warm'`、`issue_sessions.runtime_id == runtime_id` 且 `issue_sessions.config_sha256 == agent_config_sha256` 时返回 `eligible: true` |
| **受控执行包读取** | `GET /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/agent-bundle` | **仅 `Device` 票据**（拒绝 `Bearer worker` 返回 `403`） | 强校验 `(project_id, run_id, attempt)` 为当前活跃 `claimed`/`running` Attempt 且 `r.worker_device == device:generation`；返回本次执行所需的 `agent.system_prompt` 与有序挂载的完整 `skills[].{skill_id, revision, content_sha256, skill_md, files_json}`（受响应体上限约束），供 Worker 合法物化与校验哈希 |
| **会话锚点回写** | `PUT /v2/projects/{project_id}/issues/{issue_id}/sessions/{agent_id}` | **仅 `Device` 票据**（拒绝 `Bearer worker` 返回 `403`） | 请求体必传 `run_id`、`attempt`、`native_session_id`、`config_sha256`；校验 `ticket_device == runtime.device`、该 `(run_id, attempt)` 为该 Issue 最新 Attempt 且 `r.worker_device == device:generation`（已被替代或迟到 Attempt 返回 `409` 防投毒）；若新 `config_sha256` 与原记录不同则重置 `turn_count = 1`，否则递增 |

### 3.1 `claim-next` 响应结构示例（合法 JSON）

```json
{
  "claimed": true,
  "project_id": "bean-agent",
  "plan_revision": 3,
  "plan_digest": "0000000000000000000000000000000000000000000000000000000000000000",
  "issue_id": "issue_0000000000000000000000000000000000000000000000000000000000000001",
  "run_id": "run_0000000000000000000000000000000000000000000000000000000000000001",
  "attempt": 1,
  "kind": "execute",
  "agent": {
    "agent_id": "dev-ds",
    "runtime_id": "local-deepseek",
    "driver": "deepseek_api",
    "model": "deepseek-chat",
    "reasoning_effort": "high",
    "disable_native_orchestrator": true,
    "allow_dispatch_subissues": false,
    "read_only": false,
    "session_policy": "per_issue_warm",
    "config_sha256": "1111111111111111111111111111111111111111111111111111111111111111"
  },
  "skills": [
    {
      "skill_id": "go-backend-dev",
      "revision": 2,
      "content_sha256": "2222222222222222222222222222222222222222222222222222222222222222"
    }
  ],
  "resume_session": {
    "eligible": false,
    "native_session_id": "",
    "invalidated_reason": "no_prior_session"
  }
}
```

---

## 4. 执行驱动矩阵（DeepSeek API + CodeBuddy + Codex/Claude）

在 `internal/workerengine` 中抽象统一 `ExecutionDriver` 接口，屏蔽各模型/CLI 差异，并诚实声明“禁用原生 Orchestrator”的实现级别：

| 驱动标识 | 底层形态 | 固定模型与思考强度 | 禁用原生 Orchestrator 方式 | 热会话与缓存机制 | Skill 注入方式 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **`deepseek_api`**<br>（主力干活推荐） | **内置极薄 Go Tool-Calling 执行器**（直连 DeepSeek / OpenAI 兼容 HTTP API，零外部 CLI 进程启动） | 请求体固定 `model`（如 `deepseek-chat` / `deepseek-reasoner`）；支持自定义 `DEEPSEEK_BASE_URL` 与本机 `DEEPSEEK_API_KEY` | **`hard`（无 sub-agent 工具 + 沙箱命令隔离）**：工具白名单仅含 `read_file` / `write_file` / `edit_file` / `list_files` / `run_command`（只读 Agent 仅给读工具），**不注册任何 sub-agent 工具**；`run_command` 强制在**无网络 + 清洁环境（剥离 `DEEPSEEK_API_KEY` / `BEAN_*` / `Device` 票据且不挂载 `state_dir`）+ 仅挂载当前 Worktree 的 `bwrap` 沙箱**内运行（沙箱不可用时 fail-closed 拒绝启动） | HTTP/2 Keep-Alive 连接池常驻；按 `(issue_id, agent_id)` 将对话历史保存在 Worker 本地私有目录，同 Issue 续聊复用稳定前缀吃满 DeepSeek Context Caching；同 Issue 返工（Rework）重建干净 Worktree 时自动注入切换提示（说明上轮未合入补丁不在磁盘 + 审查意见）；`config_sha256` 变更立刻丢弃旧历史 | 直接拼接进稳定 System Prefix（位于仓库 `AGENTS.md` 之后、任务背景之前），不污染仓库文件 |
| **`codebuddy`**<br>（主力 CLI 支持） | 托管本机 `codebuddy` CLI（沿用 [workspace-codebuddy-worker.md](../workspace-codebuddy-worker.md) 实战经验） | 固定传 `--model <model>` 与 `--effort <effort>`；沿用本机已登录态或 `CODEBUDDY_API_KEY` / `CODEBUDDY_AUTH_TOKEN` | **`tool_filter`**：固定传 `--setting-sources none` 关闭用户/项目外部 hooks 与后台任务；切片 4 实测核对本机 `codebuddy` CLI 的多轮恢复与工具裁剪参数，不支持硬裁剪时诚实降级标注 `soft` | 若实测支持多轮恢复标志则经 `config_sha256` Freshness Gate 续聊（恢复失败自动清旧 `session_id` 重开）；否则按单轮干净会话运行 | 物化到独立只读技能目录并通过系统提示/受控路径引用，同时确保不进入 Worktree `git diff` |
| **`codex`** | 复用 [internal/adapter/codex/session.go](../../internal/adapter/codex/session.go) `codex app-server` + [warm_pool.go](../../internal/workerengine/warm_pool.go) | `-c model=<model>` + `-c model_reasoning_effort=<val>`（`max -> xhigh`） | **`hard`**：沿用既有 `--disable multi_agent` 硬禁用原生多 Agent | 进程级单槽无上下文 `WarmPool`（`thread/start` 与 `turn/start` 分离）；同 Issue 复用 `thread_id` | 通过受控开发者指令 + Worktree 外只读技能目录注入 |
| **`claude` / `agy` / `custom`** | 托管原生 CLI（参考 [internal/mux/harness.go](../../internal/mux/harness.go) `HarnessProfile`） | 按 Profile 声明传 `--model` / `--effort` | **`tool_filter` / `soft`**：Claude Code 传 `--disallowedTools Task,Agent`；未知 `custom` CLI 诚实标 `soft` | 支持 `--resume <session_id>` 的 CLI 经 Freshness Gate 续聊；不支持则走新进程 | 按工具约定物化至 Worktree 排除路径（`.git/info/exclude` 登记），提交补丁前自动剔除 |

### 4.1 为什么强烈建议给 `deepseek_api` 做内置极薄 Go 执行器？

1. **零冷启动、真常驻热**：没有 Node.js/第三方 CLI 启动的 3～10 秒冷启动开销，HTTP 长连接一直热着。
2. **分层可控边界**：工具白名单 100% 由 Go 代码控制（无 sub-agent 工具），文件写入工具层实时拦截 `write_paths` 越界、`run_command` 强制在剥离凭据的无网络 `bwrap` 沙箱内执行，并在交付提交前二次校验 `git diff` 与 `write_paths`，多层防线消除黑盒套娃与越界修改。
3. **同 Issue 缓存命中率极高**：静态 System Prompt（仓库 `AGENTS.md` + 挂载 `Skills` + 冻结项目知识卡）字节级稳定不变，DeepSeek Context Caching 成本和延迟都极低；换新 Issue 自动清零历史不串味。
4. **调度 Agent 同样适用**：对于勾选了 `allow_dispatch_subissues=true` 的强模型 Agent（如 Neon xhigh 架构师 / 阶段 3 Personal Agent），只需在工具白名单中额外挂载 [internal/mcp/server.go](../../internal/mcp/server.go) 提供的受控调度工具（建草稿/建子任务/查进度/读知识库，**仍严禁暴露 approve 与 accept 工具**），即可形成完整的“强模型拆解调度 → `ds`/CodeBuddy 干活 → 审核 Agent 审查”闭环。

---

## 5. Skill 物化与项目知识库隔离合同

参考 Multica 的 `execenv` 实践并守住 BeanAgent 的零污染红线：

1. **不污染业务 Git 提交**：
   - 凡需物化到磁盘的 `SKILL.md` 与附属文件，优先落盘到 Worker 私有目录 `<state_dir>/runs/<run_id>/skills/<skill_id>/`（权限 `0700`）；
   - 若某 CLI 强制要求工作目录内特定路径（如 `.claude/skills/` 或 `.agents/skills/`），Daemon 必须在创建临时 Worktree 后将其路径写入该 Worktree 的 `.git/info/exclude`，并在生成交付 `patch_text` 前二次断言 `git status` 不含任何物化 Skill 文件。
2. **知识库挂载与优先级固定**：
   - 注入上下文严格按优先级排序：**① 业务仓库 `AGENTS.md` / `CLAUDE.md` → ② Agent 挂载的 `Skills` → ③ 项目冻结知识 / Central Brain Top 卡 / `qbase` 选入片段 → ④ Issue 规格与上游已签收 `work_notes`**；
   - 继续沿用 [internal/brain/card.go](../../internal/brain/card.go)（15 卡 / 1536B 红线）、[internal/qbase/vault_unix.go](../../internal/qbase/vault_unix.go)（`openat` + `O_NOFOLLOW` + `Nlink == 1`）与 [internal/workerengine/prefetch.go](../../internal/workerengine/prefetch.go)（开工前一次性预取，零模型查库空转）。

---

## 6. `bean-worker daemon` 完整运行状态机

将 [cmd/bean-worker/main.go](../../cmd/bean-worker/main.go) 当前仅打印列表的 `runDaemon` 升级为完整无人值守守护进程：

```mermaid
flowchart TD
    Boot["1. 启动自发现\n加载设备票据 + 扫描本机 CLI / DeepSeek Key"] --> Reg["2. 注册与保活\nPUT /v2/runtimes/{id} 上报能力与在线心跳"]
    Reg --> Poll["3. 定向拉单循环\nPOST /v2/runtimes/{id}/claim-next\n(无任务按退避间隔等待，支持优雅 SIGTERM 排空)"]
    Poll -->|"claimed=false"| Poll
    Poll -->|"claimed=true"| Prep["4. 准备隔离现场\n建独立 Git worktree + 落盘 Skills\n+ PrepareTaskBrief 预取上下文与知识库"]
    Prep --> Fresh{"5. Freshness Gate\nresume_session.eligible\n且 config_sha256 一致?"}
    Fresh -->|"是 (同 Issue 热续聊)"| Exec["6. 包在 30s 心跳守卫内执行\nRunExecuteWithHeartbeat\n+ 流式状态上报 + 阻塞检测"]
    Fresh -->|"否 (新 Issue 或配置已变)"| Clean["清理旧会话指针 -> 开干净线程"] --> Exec
    Exec --> Check["7. 确定性验卷\n校验 write_paths 白名单 + 无网络沙箱 checks"]
    Check --> Outbox["8. 本地原子 Outbox\n先落 sha256 + completion.json\n再 HTTP 指数退避写回控制面"]
    Outbox --> Done["9. 确认回执后留 sha256 墓碑\n回写 native_session_id + 清理干净 Worktree"] --> Poll
```

**关键健壮性约定**：
- **并发度可控与目录锁兼容**：每个 `bean-worker daemon` 支持 `--concurrency N`（默认 `1`，按机器算力显式配置）；鉴于现有 [internal/workerengine/once.go](../../internal/workerengine/once.go) 对 `state` 目录持有进程级独占 `flock`，Daemon 必须作为单一进程持有该目录锁并在进程内调度多个独立并发槽（每槽独立 Worktree 与子进程），不得通过并发子调 `RunOnce` 引发目录锁争抢。
- **优雅停机**：收到 `SIGINT`/`SIGTERM` 后停止 `claim-next` 新单，等待在途 Run 写完 Outbox（或在宽限期内落盘退出），同时将本机 Runtime 状态显式上报为 `offline`。
- **单机零摩擦启动**：支持读取本机 `~/.bean/worker.json`（含本机配置的多个 Runtime，如同时挂 `deepseek_api` 和 `codebuddy`），一条 `bean-worker daemon` 即可同时托管本机全部 Runtime，不再需要手拼 12 个位置参数。

---

## 7. 实施切片拆分与验收门禁（供你确认后逐切片落地）

严格遵循 [AGENTS.md](../../AGENTS.md) “一次解决一个问题”与双子代理复测审查流程，拆分为 4 个独立可验证的后端/Worker 切片（完成后即无缝进入阶段 2 Web 工作台）：

| 切片 | 分支与计划 Slug | 改动范围 | 正常路径验收 | 拒绝 / 失败路径验收 |
| :--- | :--- | :--- | :--- | :--- |
| **切片 1** | `db-runtime-skill-agent` | 新 SQL 迁移、`internal/domain`、`internal/store/postgres`、`internal/control`、`internal/client` | Owner 创建 Skill（`limitedInput`）、Worker 凭 `Device` 票据上报 Runtime、Owner 停用/启用 Runtime 并创建绑定 Skill 的 Agent 读回 `config_sha256`；更新 Skill 或调整挂载顺序时按偏序锁级联刷新 `config_sha256` | `main` 创建/修改 Agent 或 Skill 返回 `403`；共享 `Bearer worker` 调 Runtime 上报返回 `403`；另一设备尝试覆盖已有 `runtime_id` 被拒（`403`/`409`）；`disabled` Runtime 收到心跳不会自动翻回 `online`；删除被引用的 Skill 或 Agent 返回 `409`；Skill 附件含 `../` 或 NUL 返回 `400`；`read_only=true` 且 `allow_dispatch_subissues=true` 返回 `400` |
| **切片 2** | `issue-agent-assign-and-claim` | Issue 指派接口、`bean_v2_issue_sessions`、两段式 `claim-next`、`agent-bundle` 读取、会话回写、旧 `claim` 屏蔽点名任务、补齐 3 处 Inbox 同事务建单 | 点名指派给 `dev-ds` 后，仅绑定 `local-deepseek` 的 `Device` 能 `claim-next` 领到该单并经 `agent-bundle` 读出 `system_prompt` 与 `skill_md`；同 Issue 在配置未变且 `per_issue_warm` 下返回 `resume_session.eligible=true`；入队后/执行前修改 Skill 自动刷新 `agent_config_sha256` 使旧会话 `eligible=false`；批准或替代方案自动 `resolve` 计划级 `approval_required`；既有按 `role` 派工全量回归 100% 通过 | 共享 `Bearer worker` 或其他设备调 `claim-next`/`agent-bundle`/会话回写返回 `403`；旧 `eligible-runs`/`claim`/`review-claim` 无法看到或抢走 `target_agent_id IS NOT NULL` 的点名任务；迟到旧 Attempt 写回 `issue_sessions` 返回 `409`；`main` 尝试将 `strict` 降级为 `fast` 或改派在途 Issue 被拒；并发 16 个 Worker 抢 `claim-next` 严格仅 1 个成功 |
| **切片 3** | `worker-daemon-loop-and-skills` | `cmd/bean-worker`、`internal/workerengine`、`internal/workercli` | 单进程 `bean-worker daemon` 持 `state` 锁自动登记本机 Runtime、拉取点名任务、经 `agent-bundle` 拉取并校验哈希后物化 Skill、在独立 Worktree 执行并断言 `git diff` 零 Skill 污染、走 Outbox 交卷并回写 `native_session_id` | 控制面断网时交付保留在 Outbox，重连补交不重跑；心跳收到拒签时 `defer` 覆盖结果绝不写 Outbox；收到 `SIGTERM` 停止领新单并将 Runtime 置 `offline`；多槽并发无 `state` 目录锁争抢 |
| **切片 4** | `driver-deepseek-api-and-codebuddy` | `internal/workerengine` 新增 `deepseek_api` 极薄执行器与 `codebuddy` 驱动 | 用本地 Mock OpenAI/DeepSeek HTTP Server 跑通 `deepseek_api` 多轮工具调用、同 Issue 续聊（含 Rework 干净 Worktree 切换提示）与 `write_paths` 实时拦截；用固定桩脚本验证 `codebuddy` 参数与 Skill 路径，并在实机探测核实 `codebuddy` 实际多轮与工具过滤能力；留一次脱敏实测延迟记录 | `deepseek_api` 试图越界写文件直接被文件工具拦截；`run_command` 确认运行在无网络且不含 `DEEPSEEK_API_KEY` / `BEAN_*` 凭据的 `bwrap` 沙箱内（`bwrap` 不可用时 fail-closed 拒绝启动）；API 超时或 5xx 有界重试后归因报错；`codebuddy` 旧会话恢复失败自动清 `session_id` 降级重开 |

---

## 8. 落地风险自检（前后端 6 问 + 心智防线）

- **后端 1 · 并发与一致性**：全部新增写事务与两段式 `claim-next` 严格遵守扩展后的 PG 全局偏序锁（`bean_v2_thread` → `runtimes` → `skills(asc)` → `agents(asc)` → `projects` → `issues/runs/deliveries/issue_sessions/inbox_items`），彻底消除 `skills ↔ agents` 与跨项目认领死锁；旧 `eligible-runs`/`claim`/`review-claim` 过滤 `target_agent_id IS NULL` 防止抢走点名任务；会话回写强绑当前 `(run_id, attempt)` 杜绝迟到 Attempt 投毒；`approval_required`、失联 `run_failed` 与审查通过 `awaiting_accept` 均与状态变更同事务写入 `inbox_items`。
- **后端 2 · 逻辑与异常闭环**：Worker 执行中若遇网络中断或控制面回包 `UNKNOWN`，严格复用 [internal/outbox/workflow.go](../../internal/outbox/workflow.go) 先落 `sha256` + `completion.json` 再幂等补交，绝不换键重发、绝不因写回失败重跑大模型；`deepseek_api` 超过最大轮次（默认 30 轮）或连续工具报错强制终止并返回明确失败分类，严守“退出码 0 / 模型自述完成 ≠ 任务完成”（必须通过 `write_paths` 与无网络沙箱校验）。
- **后端 3 · 单机资源边界**：`bean_v2_skills.skill_md <= 64 KiB`、`files_json <= 512 KiB`、`bean_v2_agents.system_prompt <= 32 KiB`；`deepseek_api` 单次工具读文件输出截断上限（如 32 KiB）与单 Issue 本地消息历史字节上限，超限自动压缩或拒续；Daemon 默认 `concurrency=1` 且退出后自动清理干净 Worktree，配合既有 Worktree GC 防磁盘打满；API Key 严禁写入 PostgreSQL 或 HTTP 响应。
- **前端 1 · 真实操作习惯**：本阶段虽不写 Web 页面，但 API 返回结构直接面向阶段 2 Web 工作台设计（一次请求拿到 Agent + Runtime 在线态 + 挂载 Skills 摘要，无需前端 N+1 轮询；Issue 直接携带 `assigned_agent_id`、`reviewer_agent_id`、`approval_mode` 与最新运行状态，一屏直达）。
- **前端 2 · 工作流与防破坏**：保留全部既有 `role` 派工与 `bean` / `bean-worker` CLI 命令向后兼容，不破坏现有单测与自动化脚本；把 `fast` / `strict` 审批轨做成显式字段，老方案默认保持 `strict` 行为不变。
- **前端 3 · 慢操作与防呆**：`claim-next` 长轮询/定时退避设独立超时，不占用服务端 `http.TimeoutHandler` 长阻塞（服务端响应即时返回 `claimed: false`，由 Worker 侧按退避间隔轮询）；`deepseek_api` 与 `codebuddy` 执行过程按事件增量上报运行态与摘要，失败时必释放并发槽并落盘错误原因，不留僵尸 `running` 任务。
- **心智防线（Answerability）**：
  - 全文严格区分 `[现有基线]` 与 `[本 Spec 设计]`，未把未实现表写入 `docs/spec/`；
  - 本方案经你确认后再拆第一个切片分支开工，同一时间仅推进 1 个活跃代码切片，严守编排税熔断规则。

---

## 9. 待你确认的 3 个设计细节（确认后即可启动切片 1）

1. **轻活是否允许“不先写大 Plan，直接建单条 Issue 点名派给 `ds`”？**
   - 现有 `bean_v2_issues` 强依赖 `bean_v2_plans(project_id, revision)` 外键。
   - 推荐做法：支持一个轻量接口 `POST /v2/projects/{project_id}/quick-issues`（后端自动挂到项目默认的 `fast` 计划或单 Issue 自动批准容器下），这样你在 Web 上点“新建 Issue → 指派 `@dev-ds` → 启动”一步到位，同时底层 100% 复用现有 PG 约束、Worktree、Outbox 和 6 类 Inbox，不用推翻旧表！
2. **`deepseek_api` 内置执行器的默认安全上限**：单次 Run 最多工具调用轮次设 `30` 轮、单次命令超时 `120s`；通过 `quick-issues` 建轻活时，`write_paths` 是否允许默认填全仓库范围（仍隔离在独立 Worktree + 无网络 `bwrap` 沙箱内，绝不碰当前手改分支），还是每次建单必须手填可写目录？
3. **本阶段 4 个切片的推进节奏**：是否认可按 `切片 1（DB/API）→ 切片 2（指派/拉单/Inbox 补全）→ 切片 3（Daemon 闭环与 Skill 物化）→ 切片 4（DeepSeek API + CodeBuddy 驱动）` 逐个闭环推进，每片双子代理验收后再进下一片？
