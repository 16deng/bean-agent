# 闭环 SPEC-01：阶段 1 详细设计——Runtime、Skill、具名 Agent 与 Daemon 自动执行闭环

> 归属索引：[README.md](README.md) ｜ 路线图：[../roadmap.md](../roadmap.md) ｜ 依赖基线：`KB-01` @ `d79e41e36aba53cb1db7a51df28b8988514bcdb3`（基于 `master` @ `4edb66e582aa6fcc0c58c5bf432ea8fab32e2eb9`）
> 状态：**设计已按 Owner 拍板与独立审查意见修订完成（待最终确认切片后开工写代码）**
> 口径声明：本文严格区分「`[现有基线]` 已在 `master` 落地的表/代码」与「`[本 Spec 设计]` 拟新增的 Schema/接口/驱动」，绝不把拟建能力写为现状。

---

## 1. 问题、目标与边界

### 1.1 要解决的核心问题

当前 BeanAgent 后端（`master` @ `4edb66e5`）已经具备强一致的 PostgreSQL 工作流、Outbox、心跳和知识库能力，但与目标工作方式（对齐 Multica 体验 + 用户自由编排多模型专业 Agent + 后续扩展 Personal Agent）之间存在 4 处结构断层：

1. **派工只能写抽象 `role`（岗位公海）且建单偏重**：`[现有基线]` [workflow_eligible_runs.go](../../internal/store/postgres/workflow_eligible_runs.go) 要求入队 Run 的 `worker_device IS NULL AND harness IS NULL`，无法明确“把这活派给我的 DeepSeek 开发 Agent 或 CodeBuddy 审核 Agent”；同时日常单个小任务必须先走完整的 `DraftWorkflowPlan → ApproveWorkflowPlan` 多步流程，不如 Multica 直接建单指派轻快。
2. **缺少可复用的 `Skill` 技能库与 Agent 专职化绑定**：无法给不同 Agent 永久挂载不同 `SKILL.md`（例如给审核 Agent 绑审查清单、给开发 Agent 绑 Go 规范），也缺少按 CLI 习惯自动物化 Skill 的机制。
3. **`bean-worker daemon` 尚未闭环**：`[现有基线]` [cmd/bean-worker/main.go](../../cmd/bean-worker/main.go) 的 `runDaemon` 仅定时打印 `ListEligibleRuns`，不会自动登记本机 Runtime、不会自动 `claim` 并拉起外部 Harness 执行。
4. **缺少“固定模型热会话 + 防串味 + 禁原生 Orchestrator”统一治理**：需要确保底层干活 Agent 既能**同 Issue 内快速热续聊**、又能**配置/Skill 变更后自动失效防过时（避开 Multica `#8070`）**、**跨 Issue 默认干净上下文防 Token 爆炸（避开 Multica `#11311`）**，且尽量在平台层禁用底层 CLI 自己的子编排器。

### 1.2 本阶段明确要做（阶段 1 范围）

- **数据层与控制面**：新增 `Runtime`、`Skill`、`Agent`、`Agent-Skill 绑定` 与 `Issue Session` 持久化模型及 HTTP API；在完全兼容既有 `bean_v2_plans` / `bean_v2_issues` / `bean_v2_runs` 的前提下，增加 Issue 点名指派 `assigned_agent_id`/`reviewer_agent_id`、`approval_mode`（`fast`/`strict`）、`write_scope`（`scoped`/`repo_worktree`）、单任务直建直派接口 `POST /v2/projects/{project_id}/quick-issues`、定向认领与双轨准入机制。
- **Worker Daemon 自动闭环**：将 `bean-worker daemon` 升级为真正的后台执行守护进程（自动加载本机 Runtime 配置 → 定时心跳 → 定向拉取指派给本机 Agent 的 Run → 独立 Git 隔离树 + Skill 物化不污染 `git diff` + 预取上下文与项目知识库 → 调用外部 Harness 执行 + 30s 心跳 + 确定性无网络验卷 + 本地原子 Outbox 写回）。
- **直接复用外部成熟 Harness（不自研大模型 Tool-Calling 循环）**：抽象统一 `ExecutionDriver` 适配层，优先打通 **`claude`（支持 Anthropic 与 DeepSeek Anthropic 兼容端点）**、**`codebuddy`** 与 **`codex`（复用 `codex app-server` 协议、参数与 `WarmPool` 抽象并独立封装隔离树编码驱动）**，并在同一驱动框架下兼容 **`opencode` / `pi` / `agy` / `custom`**。
- **Inbox 漏触发补齐**：顺手补全 `workflow_plan.go`（`approval_required`）、`workflow_loss.go`（失联 `run_failed`）与 `workflow_review_completion.go`（独立审查通过转 `awaiting_accept`）的同事务 `inbox_items` 建单。

### 1.3 本阶段明确不做（及重开条件）

- **不自研内置 Go LLM Tool-Calling 执行循环**：已由 Owner 明确拍板直接复用成熟外部 Harness（如 Claude Code 接 DeepSeek 端点、CodeBuddy CLI、Codex、OpenCode 等），避免重复造轮子维护工具循环与上下文压缩。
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
    Dev["bean_devices\n(已配对设备)"] -->|"1:N"| RT["bean_v2_runtimes\n(设备 + 外部 Harness 驱动 + 能力 + 在线心跳)"]
    RT -->|"1:N 强绑定"| AG["bean_v2_agents\n(具名员工 · 固定模型/思考强度\n禁原生编排 · 会话策略 · config_sha256)"]
    SK["bean_v2_skills\n(SKILL.md 技能包 · content_sha256)"] <-->|"M:N 有序挂载"| AG
    Proj["bean_projects\n(项目 · 挂知识库)"] -->|"1:N"| Plan["bean_v2_plans\n(plan_kind: formal / quick)"]
    Plan -->|"1:N"| Issue["bean_v2_issues\n(父子任务 · write_scope\nassigned_agent_id)"]
    AG -->|"点名指派"| Issue
    Issue -->|"1:N"| Run["bean_v2_runs\n(认领时冻结 model/config_sha256)"]
    Issue <-->|"按 (issue, agent) 保鲜"| Sess["bean_v2_issue_sessions\n(native_session_id + config_sha256)"]
```

### 2.2 新增表结构草案（`[本 Spec 设计]`）

```sql
-- 1. Runtime：某台已配对设备上的一个外部 Harness 实例（同台机器可挂多个命名实例，如 claude 接 DeepSeek 端点与 claude 原生）
CREATE TABLE bean_v2_runtimes (
    runtime_id text PRIMARY KEY CHECK (runtime_id ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    device text NOT NULL CHECK (device ~ '^[A-Za-z0-9_-]{1,96}$'),
    driver text NOT NULL CHECK (driver IN (
        'claude', 'codebuddy', 'codex', 'opencode', 'pi', 'agy', 'custom'
    )),
    display_name text NOT NULL CHECK (char_length(display_name) <= 128 AND char_length(btrim(display_name)) > 0),
    -- 仅存非敏感执行元数据（Profile 标识、命令路径、CLI 版本等）；
    -- API Key / Auth Token / Provider 私有 ENV 严禁入库或经 HTTP 传输，仅由 Worker 本机配置/环境变量持有
    config_json jsonb NOT NULL DEFAULT '{}' CHECK (
        jsonb_typeof(config_json) = 'object' AND pg_column_size(config_json) <= 16384
    ),
    -- 能力声明：支持模型列表、支持的热会话机制、Skill 注入模式等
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
-- bean_v2_plans：区分正式多任务方案（formal）与单任务直建容器（quick），互不覆盖且支持并发多个 quick 任务
ALTER TABLE bean_v2_plans
    ADD COLUMN plan_kind text NOT NULL DEFAULT 'formal' CHECK (plan_kind IN ('formal', 'quick')),
    ADD COLUMN quick_idempotency_key text CHECK (quick_idempotency_key ~ '^[A-Za-z0-9._:-]{1,128}$'),
    ADD COLUMN quick_payload_sha256 text CHECK (quick_payload_sha256 ~ '^[0-9a-f]{64}$'),
    ADD CONSTRAINT bean_v2_plans_quick_idempotency_check CHECK (
        (plan_kind = 'formal' AND quick_idempotency_key IS NULL AND quick_payload_sha256 IS NULL)
        OR (plan_kind = 'quick' AND quick_idempotency_key IS NOT NULL AND quick_payload_sha256 IS NOT NULL)
    );

-- 重建单项目唯一活跃方案索引：仅约束 formal 方案最多 1 份 approved，允许多个并发 quick 单任务并存
DROP INDEX bean_v2_plans_one_approved;
CREATE UNIQUE INDEX bean_v2_plans_one_approved
    ON bean_v2_plans(project_id)
    WHERE status = 'approved' AND plan_kind = 'formal';

CREATE UNIQUE INDEX bean_v2_plans_quick_idem_idx
    ON bean_v2_plans(project_id, quick_idempotency_key)
    WHERE plan_kind = 'quick';

-- bean_v2_issues：增加点名指派、审批轨与显式写入范围模式（均带安全默认值，100% 兼容既有测试）
-- 注：既有 domain.validWorkflowPath 明确禁止 write_paths 出现 "."；因此全仓单任务显式用 write_scope='repo_worktree'
-- （配合 write_paths='{}' 且仅限 approval_mode='fast'），交付校验仍逐文件执行 validWorkflowPath 拒绝 .git / .. / 绝对路径
ALTER TABLE bean_v2_issues
    ADD COLUMN assigned_agent_id text REFERENCES bean_v2_agents(agent_id),
    ADD COLUMN reviewer_agent_id text REFERENCES bean_v2_agents(agent_id),
    ADD COLUMN approval_mode text NOT NULL DEFAULT 'strict' CHECK (approval_mode IN ('fast', 'strict')),
    ADD COLUMN write_scope text NOT NULL DEFAULT 'scoped' CHECK (write_scope IN ('scoped', 'repo_worktree')),
    ADD CONSTRAINT bean_v2_issues_distinct_review_agent CHECK (
        assigned_agent_id IS NULL OR reviewer_agent_id IS NULL OR assigned_agent_id <> reviewer_agent_id
    ),
    ADD CONSTRAINT bean_v2_issues_write_scope_check CHECK (
        write_scope <> 'repo_worktree' OR (approval_mode = 'fast' AND cardinality(write_paths) = 0)
    );

-- bean_v2_runs：冻结本次认领执行实际生效的 Agent、模型、思考强度与配置指纹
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

### 2.4 向后兼容与全链路一致性合同（切片 2 必改清单）

1. **`formal` 方案与 `quick` 单任务严格隔离**：
   - [workflow_plan.go](../../internal/store/postgres/workflow_plan.go) 的 `ApproveWorkflowPlan`（含 `newerApproved` 检查、旧方案转 `superseded` 及禁止对 `plan_kind='quick'` 二次调用）与 [workflow_eligible_runs.go](../../internal/store/postgres/workflow_eligible_runs.go) 的单方案查询全部增加 `AND plan_kind = 'formal'`；`DraftWorkflowPlan` 严禁传入 `write_scope = 'repo_worktree'`；
   - [workflow_combination.go](../../internal/store/postgres/workflow_combination.go) 显式限定 `plan_kind = 'formal'`（单任务 `quick` 直接走单交付 `AcceptWorkflowDelivery`，不进入多 Issue 组合验卷）。
2. **`write_scope` 全链路统一校验与 SHA-256 兼容**：
   - 在 `internal/domain` 新增统一函数 `CheckWorkflowWriteScope(writeScope string, writePaths, touchedPaths []string) error`：当 `writeScope` 为 `""` 或 `"scoped"` 时直接委派既有 `CheckWorkflowWritePaths`；当 `writeScope == "repo_worktree"` 时断言 `len(writePaths) == 0` 并对 `touchedPaths` 中**每个路径逐一调用 `validWorkflowPath`**（严禁 `.git/**`、`..`、绝对路径、`\`、`:`、控制字符与 `.`）。
   - `domain.WorkflowIssueSpec` 新增 `WriteScope string`（`json:"write_scope,omitempty"`）：`Freeze()` 校验枚举值、将 `"scoped"` 归一化为 `""` 省略序列化（确保既有 `formal` 方案的 `spec_json` 与 `plan.Digest` **字节级 100% 不变**），且**强制不变式：`WriteScope == "repo_worktree"` 仅允许 `len(s.Issues) == 1 && len(issue.WritePaths) == 0`**（杜绝多 Issue 绕过 `validWorkflowWriteScopes` 路径冲突检查）。
   - 切片 2/3 必须同步覆盖全部调用面：① `frozenWorkflowIssue` / `verifyFrozenWorkflowScope`（[workflow_claim.go](../../internal/store/postgres/workflow_claim.go)，将 DB `'scoped'` 与归一化 `""` 做等价比对）；② [workflow_completion.go](../../internal/store/postgres/workflow_completion.go) 与 [internal/control/workflow_completion.go](../../internal/control/workflow_completion.go)；③ [workflow_execute_retry.go](../../internal/store/postgres/workflow_execute_retry.go) 的冻结列比对；④ [internal/domain/workflow_execute_manifest.go](../../internal/domain/workflow_execute_manifest.go) 与 [workflow_execute_manifest.go](../../internal/store/postgres/workflow_execute_manifest.go)（透传 `WriteScope`）；⑤ [internal/workspace/workflow_edits.go](../../internal/workspace/workflow_edits.go) 的 `captureWorkingDelta`（改为调 `CheckWorkflowWriteScope`，避免 Worker 交卷前自验对 `repo_worktree` 必报 `Denied`）。
3. **点名指派全入队路径继承、外键偏序预锁与旧 `role` 隔离**：
   - 既有旧接口 `eligible-runs` / `claim` / `review-claim` 维持要求 `h.admitWorkflow != nil` 且**必须显式过滤 `r.target_agent_id IS NULL`**，防止旧 Worker 抢走点名任务；
   - 全部 4 处既有入队路径同步继承 `target_agent_id`：[workflow_run.go](../../internal/store/postgres/workflow_run.go)（`DelegateWorkflowRun`）、[workflow_rework.go](../../internal/store/postgres/workflow_rework.go)（`DelegateWorkflowRework`）、[workflow_execute_retry.go](../../internal/store/postgres/workflow_execute_retry.go)（`RetryWorkflowExecute`）写入 `target_agent_id = i.assigned_agent_id`；[workflow_review.go](../../internal/store/postgres/workflow_review.go)（`DelegateWorkflowReview`）写入 `target_agent_id = i.reviewer_agent_id`，避免返工、失联重试或派审时新 Run 逃逸回公海。
   - **外键隐式 `FOR KEY SHARE` 防死锁铁律**：在 PostgreSQL 中，向 `bean_v2_runs` 插入非空 `target_agent_id` 时外键触发器会对 `bean_v2_agents(target_agent_id)` 隐式加 `FOR KEY SHARE`（与 `PUT/DELETE /v2/agents` 的 `FOR UPDATE` 互斥）。若在持有 `bean_projects FOR UPDATE` / `bean_v2_issues FOR UPDATE` 后才隐式锁 `bean_v2_agents`，会与 `PUT/DELETE /v2/agents` 形成 AB-BA 死锁（`40P01`）。因此**全部 5 处写 `bean_v2_runs.target_agent_id` 的路径（上述 4 处入队路径 + 下文 `CompleteWorkflowExecute` 具名审核自动入队）均须统一遵循“无锁预读目标 `agent_id` → 在 `lockThread`/`lockWorkflowDevice` 之后、`lockWorkflowProject` 之前先对非空目标 `bean_v2_agents(agent_id FOR SHARE)` 预加锁 → 持 `FOR UPDATE OF i` 后复核 `i.assigned_agent_id`/`i.reviewer_agent_id` 与预锁值一致（若并发改派导致漂移则回滚重试或返 `409 Stale`，严禁在项目锁内插入未预锁的 `target_agent_id`）”**，从而严格保持全局偏序锁无环。
4. **独立审查门禁单一真源 + 分配期跨设备防死锁 + 具名审核自动入队**：
   - 保持 `plan.Spec.Reviewer != ""` 作为全部 6 处既有门禁（`CompleteWorkflowExecute`、`DelegateWorkflowReview`、`lockWorkflowReview`、`CompleteWorkflowReview`、`AcceptWorkflowDelivery`、`DelegateWorkflowRework`）的**唯一冻结真源**：
     - 对 `formal` 方案：`PATCH .../assignment` 仅当 `plan.Spec.Reviewer != ""` 时允许设置 `reviewer_agent_id`（否则返回 `400`，杜绝“写了 `reviewer_agent_id` 却无冻结审查要求”的割裂状态）；
     - 对 `quick-issues`：只要请求传入 `reviewer_agent_id`，创建时同步写入 `plan.Spec.Reviewer = "reviewer"` 纳入 `plan.Digest`，天然激活全部 6 处既有审查门禁。
   - **指派期跨设备防死锁**：`quick-issues` 与 `PATCH .../assignment` 在同时存在 `assigned_agent_id` 与 `reviewer_agent_id` 时，均在事务内按偏序校验两者绑定 Runtime 的 **`assigned_runtime.device <> reviewer_runtime.device`**（同设备直接返回 `400`，避免建单成功却在 `claim-next` 永久死锁）；`claim-next` / `lockWorkflowReview` / `CompleteWorkflowReview` 继续保留运行时设备围栏作纵深防御。
   - **具名审核自动入队**：当 `CompleteWorkflowExecute` 将 Issue 流转至 `in_review` 且 `i.reviewer_agent_id IS NOT NULL` 时，按上述第 3 条外键偏序预锁约定（在 `lockWorkflowDevice` 之后、`lockWorkflowProject` 之前先对预读的 `i.reviewer_agent_id` 取 `bean_v2_agents FOR SHARE`，持 `FOR UPDATE OF i, r` 后复核未漂移且 `c.Attempt < math.MaxInt32`），在**同一事务内**直接插入 `kind='review'` 的 `queued` Run（`attempt = c.Attempt + 1`、`target_agent_id = i.reviewer_agent_id`、`target_delivery_id = delivery_id`、`target_delivery_sha256 = delivery_digest`、`upstream_deliveries_json` 继承原执行 Run、`idempotency_key = "auto_review:" + delivery_id`、`request_payload_sha256` 复用 `WorkflowReviewRequest.PayloadDigest` 64-hex 口径），使审核 Agent Daemon 自动接单；`i.reviewer_agent_id IS NULL` 的旧路径保持原状待 `DelegateWorkflowReview` 派审。
5. **配置指纹冻结时机（规避 `#8070`）**：`model_snapshot`、`reasoning_effort_snapshot` 与 `agent_config_sha256` 在 **`claim-next` 认领事务内**依据当时生效的 `bean_v2_agents` 与有序挂载的 `bean_v2_skills` 现场冻结（而不在入队时冻结），确保 Freshness Gate（`issue_sessions.config_sha256 == run.agent_config_sha256`）永远对照本次实际下发的配置。
6. **`inbox_items` 计划级去重与旧草稿自动收敛**：`DraftWorkflowPlan` 写入计划级 `approval_required` 时使用**带项目前缀的 `dedupe_key = "approval:" + project_id + ":" + revision`**（防止命中全局唯一索引 `inbox_items_active_dedupe` 跨项目冲突）；当 `ApproveWorkflowPlan` 批准 `formal` 方案 `revision = R` 或旧方案转 `superseded` 时，在同一事务内自动将该项目全部 `plan_revision <= R` 的活跃计划级 `approval_required` 条目 `resolve`（同步收敛因 `newerApproved` 已永久不可批的旧草稿）。

---

## 3. HTTP API 契约、双轨准入与全局偏序锁（`internal/control`）

沿用 [pg-lock-order.md](../../.dev/tech/pg-lock-order.md) 全部安全红线：默认 `127.0.0.1` loopback 监听、`DisallowUnknownFields` 严格反序列化、写事务统一 `ReadCommitted`。凡涉及 `skill_md` / `files_json` / `system_prompt` / `goal` 的写入接口均须使用 `limitedInput` 设置显式上限（避免受默认 16 KiB `input()` 截断）。

**扩展后的 PostgreSQL 全局偏序锁（严禁逆序加锁）**：
`bean_v2_thread`（`lockThread` / `lockWorkflowDevice`）→ `bean_v2_runtimes`（按 `runtime_id` 升序）→ `bean_v2_skills`（按 `skill_id` 升序）→ `bean_v2_agents`（按 `agent_id` 升序）→ `bean_projects`（按 `project_id` 升序）→ `bean_v2_plans / bean_v2_issues / bean_v2_runs / bean_v2_deliveries / bean_v2_issue_sessions / inbox_items`。

### 3.1 新增与扩展控制面接口总表

| 领域 | 方法与路径 | 角色权限 | 语义、偏序锁与安全校验规则 |
| :--- | :--- | :--- | :--- |
| **Runtime 上报与下线** | `PUT /v2/runtimes/{runtime_id}` | **仅 `Device` 票据**（拒绝 `Bearer worker` 返回 `403`） | 事务内先调 `lockWorkflowDevice`（锁 `bean_v2_thread` 防并发设备吊销竞态）提取可信 `device`（**绝不信任请求体 `device`**）；拒绝 `config_json` 出现敏感凭据或 `BEAN_*` 字段；若 `runtime_id` 已存在且归属其他设备返 `403`/`409` 防劫持；请求可选 `status` 仅限 `'online'`（默认）或 `'offline'`（供 `SIGTERM` 优雅下线），**当库中为 `'disabled'` 时两者均严禁覆写 `disabled`**（仅刷新 `last_seen_at` 与能力元数据） |
| **Runtime 管控** | `PATCH /v2/runtimes/{runtime_id}/status` · `GET /v2/runtimes` | `PATCH` 仅 owner；`GET` 为 owner/main | Owner 可显式停用/启用 Runtime（`disabled` ↔ `online`）；`GET` 列表联动检查 `bean_devices.revoked_at IS NULL` 且超过 90s 未心跳投影为 `offline` |
| **Skill 管理** | `PUT /v2/skills/{skill_id}` · `DELETE /v2/skills/{skill_id}` | 仅 owner | `limitedInput` 上限 1 MiB；校验相对路径、无 `..`、无 NUL，重算 `content_sha256` 后按全局偏序先锁 `bean_v2_skills(skill_id)` 再按 `agent_id` 升序锁绑定 Agent 级联刷新 `config_sha256`；有 Agent 绑定时 `DELETE` 返回 `409` |
| **Skill 查询** | `GET /v2/skills` · `GET /v2/skills/{skill_id}` | owner / main | 列出/查看技能包详情 |
| **Agent 管理** | `PUT /v2/agents/{agent_id}` · `DELETE /v2/agents/{agent_id}` | 仅 owner | `limitedInput` 上限 128 KiB；按全局偏序先锁 `bean_v2_runtimes(runtime_id)` → 按 `skill_id` 升序锁全部目标 `bean_v2_skills` → 写 `bean_v2_agents` 与有序 `bean_v2_agent_skills`（防止与 `PUT/DELETE /v2/skills` 形成死锁）；`read_only=true` 禁止 `allow_dispatch_subissues=true`；若被任意 Issue 或 Run 引用则 `DELETE` 返回 `409`（推荐软停用 `enabled=false`） |
| **Agent 查询** | `GET /v2/agents` · `GET /v2/agents/{agent_id}` | owner / main | 返回 Agent 配置、绑定 Runtime 在线状态与已挂载 Skill 摘要 |
| **轻活直建直派** | `POST /v2/projects/{project_id}/quick-issues` | **仅 owner**（阶段 1 拒绝 `main` 返回 `403`） | `limitedInput` 上限 128 KiB；必填 `idempotency_key`、`base_commit`、`title`、`assigned_agent_id`，可选 `goal`（缺省回退 `title`）、`reviewer_agent_id`、`write_scope`（缺省且无 `write_paths` 时默认 `repo_worktree`）、`write_paths`、`checks_resolved`、`knowledge_manifest`、`auto_start`（默认 `true`）；规范化计算全请求体 `quick_payload_sha256`。**先无锁预查目标 Agent 的 `runtime_id`，再按全局偏序 `bean_v2_runtimes(asc FOR SHARE)` → `bean_v2_agents(asc FOR SHARE)` → `bean_projects(FOR UPDATE)` 加锁；优先按 `(project_id, quick_idempotency_key)` 做幂等重放（同 `quick_payload_sha256` 直接返回原回执——即使期间 Agent 被停用，异荷载返 `409 KeyConflict`）**；仅新单校验 `agent.runtime_id` 未漂移（漂移返 `409 Stale`）、`enabled=true`、项目归属、`read_only=true` 禁止 `repo_worktree`/非空 `write_paths`、及存在 `reviewer_agent_id` 时 `assigned_runtime.device <> reviewer_runtime.device`（同设备返 `400`）。确定性映射写入 `bean_v2_plans(plan_kind='quick', status='approved', created_by='owner', approved_by='owner')`（`issue_key="quick-1"`、`role="quick"`、`acceptor="owner"`、`reviewer="reviewer"` 当且仅当有 `reviewer_agent_id`）、物化 `bean_v2_issues(approval_mode='fast')`、对 `knowledge_manifest` 逐条调用 `shareWorkflowNote` 写入 `bean_v2_shared_notes`，并在 `auto_start=true` 时同事务入队 attempt 1 `queued` Run（`idempotency_key="quick:" + quick_idempotency_key`，`target_agent_id=assigned_agent_id`） |
| **Issue 点名指派** | `PATCH /v2/projects/{project_id}/issues/{issue_id}/assignment` | owner（阶段 1 `main` 仅限受控改派） | 若 `actor == "main"` 先取 `lockThread`（`bean_v2_thread`）；无锁预查本次请求涉及的**全部双侧目标 Agent 及其 `runtime_id`（单侧改派时一并预读 Issue 现有对侧 `assigned_agent_id`/`reviewer_agent_id` 及对应 `runtime_id`）**，按全局偏序对去重升序集合加锁 `bean_v2_runtimes(asc FOR SHARE)` → `bean_v2_agents(asc FOR SHARE)` → `bean_projects(FOR UPDATE)` → `FOR UPDATE OF i`，并在持锁后复核现有对侧 Agent 与各 `agent.runtime_id` 未漂移（漂移则重试或返 `409 Stale`）。改派 `assigned_agent_id` 仅限 Issue 为 `pending`/`ready` 且无 `claimed`/`running` 执行 Run（若最新执行 Run 为 `status='queued'` 则同事务同步更新其 `target_agent_id`）；改派 `reviewer_agent_id` 仅限 `plan.Spec.Reviewer != ""`、Issue 为 `pending`/`ready`/`in_review`/`rework` 且无 `claimed`/`running` 审查 Run（若有 `queued` 审查 Run 同事务同步更新 `target_agent_id`）。校验 `enabled=true`、项目归属、`assigned_runtime.device <> reviewer_runtime.device`、`read_only=true` 禁止派给非空 `write_paths` 或 `write_scope='repo_worktree'` 的执行 Issue（`400`）；`main` 严禁降级 `strict -> fast` |
| **定向拉单（Daemon）** | `POST /v2/runtimes/{runtime_id}/claim-next` | **仅 `Device` 票据**（拒绝 `Bearer worker` 返回 `403`） | **两段式协议防跨项目死锁**：① 只读扫描 `r.status='queued'` 且 `r.target_agent_id` 归属该 `runtime_id`（`agent.enabled=true`）的 FIFO 候选 `(project_id, run_id, agent_id)`，且对 `kind='review'` 预过滤掉原执行设备等于 `runtime.device` 的不可领条目避免堵死队列；② 逐条在独立单项目 `ReadCommitted` 事务内严格按 `lockWorkflowDevice`（`bean_v2_thread`）→ `bean_v2_runtimes(runtime_id FOR SHARE)` → `bean_v2_agents(agent_id FOR SHARE)` 加锁后，无行锁 `SELECT` `bean_v2_agent_skills JOIN bean_v2_skills`（因 `PUT /v2/skills` 与 `PUT /v2/agents` 均必持 `bean_v2_agents FOR UPDATE`，天然强一致且零逆序死锁）→ `lockWorkflowProject` → `FOR UPDATE OF i, r`。事务内全量复核：`ticket_device == runtime.device`、`runtime.status='online'`、`agent.enabled=true`、`agent.runtime_id == runtime_id`、`agent.project_id` 归属、`r.target_agent_id == agent_id`、`r.status='queued'`、`plan.status='approved'`、最新 `attempt`、上游 `pins`、**`kind='execute'` 再次拦阻 `agent.read_only=true` 接手可写 Issue（堵死指派后改 Agent 变性窗口）**、`kind='review'` 复核独立设备隔离；原子写入 `worker_device = device:generation`、`harness = runtime.driver`、`model_snapshot`、`reasoning_effort_snapshot`、`agent_config_sha256`、`status='claimed'` 并返回 Freshness Gate 与 `start`/`review-start` 全部必填字段 |
| **受控执行包读取** | `GET /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/agent-bundle` | **仅 `Device` 票据**（拒绝 `Bearer worker` 返回 `403`） | 采用 **`RepeatableRead + ReadOnly`** 单快照事务（零行锁、无死锁、杜绝读到“旧 `config_sha256` + 新 `skill_md`”撕裂内容）原子核验设备未吊销、`(project_id, run_id, attempt)` 为当前活跃 `claimed`/`running` Attempt、`r.worker_device == device:generation` **且 `agent.config_sha256 == r.agent_config_sha256`（失配返 `409 Stale`）**；返回 `agent.system_prompt` 与有序完整 `skills[].{skill_id, revision, content_sha256, skill_md, files_json}` |
| **受控审查证据读取** | `POST /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/review-input` | **仅 `Device` 票据**（拒绝 `Bearer worker` 返回 `403`） | 暴露既有 `Store.ReadWorkflowReviewInput`（补全远端审核 Daemon 读取目标交付 `patch_text` 与 checks 的 HTTP 入口），走下文 3.2 双轨准入 |
| **会话锚点回写** | `PUT /v2/projects/{project_id}/issues/{issue_id}/sessions/{agent_id}` | **仅 `Device` 票据**（拒绝 `Bearer worker` 返回 `403`） | 请求体必传 `run_id`、`attempt`、`native_session_id`、`config_sha256`；按 `lockWorkflowDevice` → `bean_v2_runtimes(FOR SHARE)` → `bean_v2_agents(agent_id FOR SHARE)` → `lockWorkflowProject` → `FOR UPDATE OF i, r` 加锁。强校验：`ticket_device == runtime.device`、**`r.target_agent_id == {agent_id}`**（防同设备跨 Agent 投毒）、**`request.config_sha256 == r.agent_config_sha256`**（防伪造指纹绕过 Freshness Gate）、**`r.status IN ('running', 'completed', 'failed')`**（拒 `queued`/`claimed`/`needs_check`）、该 `(run_id, attempt)` 为该 Issue 最新 Attempt 且 `r.worker_device == device:generation`（迟到/被替代返回 `409`）；`runtime_id` 严格由服务端取 `agent.runtime_id`；`config_sha256` 变更重置 `turn_count = 1`，否则递增 |

### 3.2 既有执行/审查全链路的双轨准入契约（打通 `admitWorkflow`）

`[现有基线]` [internal/control/workflow_start.go](../../internal/control/workflow_start.go) 与 [internal/control/workflow_review_claim.go](../../internal/control/workflow_review_claim.go) 在默认 `h.admitWorkflow == nil` 时会对 `start`/`heartbeat`/`execute-input-manifest`/`execute-upstream-patches`/`review-start`/`review-heartbeat` 直接返回 `403 Denied`。为让新 Daemon 在默认配置下无缝复用既有执行/审查状态机且 100% 兼容旧路径，切片 2 落地**双轨准入**：

1. **旧 `role` 发现与认领接口**（`eligible-runs` / `claim` / `review-claim`）：维持要求 `h.admitWorkflow != nil`，且仅处理 `r.target_agent_id IS NULL`。
2. **共享认领后生命周期接口**（`PUT .../start`、`PUT .../heartbeat`、`POST .../execute-input-manifest`、`POST .../execute-upstream-patches`、`PUT .../review-start`、`PUT .../review-heartbeat`、`POST .../review-input`）：
   - `control` 层移除无条件 `h.admitWorkflow == nil` 拦截，透传入 `store`（`lockWorkflowExecution` / `lockWorkflowReview`）；
   - `store` 层先无锁预查 `(r.target_agent_id, a.runtime_id)`：
     - **当 `r.target_agent_id IS NULL`（旧轨）**：强制校验 `admit != nil && admit(scope)`，与基线行为完全一致；
     - **当 `r.target_agent_id IS NOT NULL`（具名 Agent 轨）**：不再依赖 `h.admitWorkflow`，严格按 `lockWorkflowDevice`（`bean_v2_thread`）→ `bean_v2_runtimes(runtime_id FOR SHARE)` → `bean_v2_agents(target_agent_id FOR SHARE)` → `lockWorkflowProject`（`bean_projects`）→ `FOR UPDATE OF i, r`（审查含 `d`）偏序加锁，并实时复核 `r.target_agent_id == locked_agent_id`、`agent.runtime_id == locked_runtime_id`、`device == runtime.device`、`runtime.status == 'online'`、`runtime.driver == r.harness`、`r.harness == request.Harness`、`agent.enabled == true`、`agent.project_id` 归属（以及审查时的独立设备隔离）；任一条件失效（如中途 Owner 停用 Runtime 或 Agent）立即返回 `403 Denied`（心跳拒签触发 Worker 停机不交卷）。

### 3.3 `claim-next` 响应结构示例（合法 JSON）

> 注：`kind = "execute"` 时返回 `base_commit`、`issue_key`、`write_scope`、`write_paths`、`upstream_deliveries`（供直接调用 `PUT .../start`）；`kind = "review"` 时额外返回 `target_delivery_id`、`target_delivery_sha256`、`target_run_id`、`target_attempt`（供直接调用 `PUT .../review-start` 与 `POST .../review-input`）。

```json
{
  "claimed": true,
  "project_id": "bean-agent",
  "plan_revision": 3,
  "plan_kind": "quick",
  "plan_digest": "0000000000000000000000000000000000000000000000000000000000000000",
  "issue_id": "issue_0000000000000000000000000000000000000000000000000000000000000001",
  "issue_key": "quick-1",
  "base_commit": "4edb66e582aa6fcc0c58c5bf432ea8fab32e2eb9",
  "run_id": "run_0000000000000000000000000000000000000000000000000000000000000001",
  "attempt": 1,
  "kind": "execute",
  "write_scope": "repo_worktree",
  "write_paths": [],
  "upstream_deliveries": [],
  "agent": {
    "agent_id": "dev-ds",
    "runtime_id": "local-claude-ds",
    "driver": "claude",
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

## 4. 外部 Harness 复用驱动矩阵（`internal/workerengine`）

本阶段**直接复用成熟的外部编码 Harness CLI**，不重复自研 LLM Tool-Calling 循环。在 `internal/workerengine` 中抽象统一 `ExecutionDriver` 接口，参考既有 [internal/mux/harness.go](../../internal/mux/harness.go) 的 `HarnessProfile` 与 Multica `execenv` 实践，屏蔽各 CLI 启动参数、热会话恢复与 Skill 注入差异，并诚实声明“禁用原生 Orchestrator”的实现级别。**硬性约定：凡执行 `kind = "review"` Run，无论目标 Agent 的 `read_only` 字段为何，驱动层一律强制只读模式。**

| 驱动标识 | 底层复用 Harness 与典型用法 | 固定模型与思考强度 | 禁用原生 Orchestrator 方式 | 热会话与失效恢复机制 | Skill 注入方式 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **`claude`**<br>（主力推荐：兼跑 Claude 与 **DeepSeek API**） | 托管本机 `claude` CLI；在 Worker 本机 `~/.bean/worker.json` 配置独立命名 Runtime（如 `local-claude-ds`），通过本机环境变量注入 `ANTHROPIC_BASE_URL=https://api.deepseek.com/anthropic` 与 `ANTHROPIC_AUTH_TOKEN` 即可零代码直跑 DeepSeek 模型，同时支持另一 Runtime 跑原生 Claude | 固定传 `--model <model>`（如 `deepseek-chat` / `deepseek-reasoner` / `claude-sonnet-...`）；按 CLI 支持映射思考参数 | **`tool_filter`**：固定传 `--disallowedTools Task,Agent` 裁剪子 Agent 派发工具；只读 Agent 或 `kind='review'` 同步裁剪写文件/执行工具并启用只读权限模式 | 支持 `--resume <session_id>` 经 `config_sha256` Freshness Gate 同 Issue 续聊；Rework 重建干净隔离树时注入切换说明；恢复报错自动清旧 `session_id` 回退新会话 | `--append-system-prompt` 注入系统指令 + Worker 私有技能目录或隔离树 `.claude/skills/`（通过私有临时仓 `git rev-parse --git-path info/exclude` 登记，交卷前移除并断言零污染） |
| **`codebuddy`**<br>（主力 CLI 支持） | 托管本机 `codebuddy` CLI（沿用 [workspace-codebuddy-worker.md](../workspace-codebuddy-worker.md) 实战经验） | 固定传 `--model <model>` 与 `--effort <effort>`；沿用本机已登录态或 `CODEBUDDY_API_KEY` / `CODEBUDDY_AUTH_TOKEN` | **`tool_filter` / `soft`**：固定传 `--setting-sources none` 关闭用户/项目外部 hooks 与后台任务；切片 4 在实机核对本机 `codebuddy` CLI 的多轮恢复与工具裁剪参数，不支持硬裁剪时诚实标 `soft` | 若实测支持多轮恢复标志则经 Freshness Gate 续聊（失败自动清旧 `session_id` 重开）；否则按单轮干净会话运行 | 物化到独立只读技能目录并通过系统提示/受控路径引用，确保不进入隔离树 `git diff` |
| **`codex`**<br>（强推理/架构主控推荐） | 复用 [internal/adapter/codex/session.go](../../internal/adapter/codex/session.go) 的 `codex app-server` JSON-RPC 协议、`-c model`/`--disable multi_agent` 参数与 [warm_pool.go](../../internal/workerengine/warm_pool.go) `WarmPool` 抽象；因既有 `codex.Open` 禁用了 `shell_tool`/`unified_exec` 仅供受限单文件会话使用，切片 4 在不破坏既有受限会话的前提下独立封装面向隔离工作树的编码驱动 | `-c model=<model>` + `-c model_reasoning_effort=<val>`（`max -> xhigh`） | **`hard`**：沿用既有 `--disable multi_agent` 硬禁用原生多 Agent | 进程级单槽无上下文 `WarmPool`（`thread/start` 与 `turn/start` 分离）；同 Issue 复用 `thread_id` | 通过受控开发者指令 + 隔离树外只读技能目录注入 |
| **`opencode` / `pi` / `agy` / `custom`** | 托管对应外部 CLI（对齐 [internal/mux/harness.go](../../internal/mux/harness.go) `BuiltinHarnesses`；`opencode` 亦原生支持 DeepSeek OpenAI 兼容端点） | 按驱动配置固定传 `--model` 等标志；Provider Key 仅放 Worker 本机环境 | **`tool_filter` / `soft`**：按具体 CLI 支持传禁子代理标志，未知 `custom` 诚实标 `soft` | 支持恢复标志的 CLI 走 Freshness Gate；不支持则走新进程 | 物化到 Worker 私有目录或经私有临时仓 `git rev-parse --git-path info/exclude` 登记，交卷前移除并断言零污染 |

### 4.1 复用外部 Harness 时的两层边界（安全口径诚实声明）

直接复用外部 Harness 省去了维护文件编辑工具、上下文压缩和模型协议兼容的成本，同时必须诚实划清“**执行期**”与“**验收期**”两层隔离边界：

1. **执行期（外部 Harness 子进程）**：
   - **独立临时仓库与隔离树**：沿用 [internal/workspace/workflow_edits.go](../../internal/workspace/workflow_edits.go) 的 `project.WithWorkflowBase` 在 Worker 私有临时仓库中签出独立隔离工作树，绝不触碰用户主仓库或手改分支；
   - **最小环境变量注入**：启动子进程前显式剥离 `BEAN_*`、控制面 `Device` 票据及其他 Runtime 的环境变量，仅透传当前 Runtime 在 `~/.bean/worker.json` 中显式声明的 Provider 环境（例如 `local-claude-ds` 仅见 DeepSeek 的 `ANTHROPIC_BASE_URL` / `ANTHROPIC_AUTH_TOKEN`，绝看不到控制面凭据或 CodeBuddy Key）；
   - **说明**：外部 Harness 执行期需要发起出站 HTTPS 调用模型 API，因此不宣称“执行期断网”，而是靠私有隔离树 + 最小凭据面 + 禁原生编排收敛风险。
2. **确定性验收期（BeanAgent Worker + Server 双重验卷）**：
   - **绝不轻信“Harness 退出码 0 / 模型自述完成”**：子进程退出后，由 BeanAgent Worker 先清理任何工作树内物化的 Skill 目录，独立生成 `git diff`，通过 `CheckWorkflowWriteScope` 校验零越界/零 Skill 污染，并在**无网络 + 剥离所有 Provider Key 与 `BEAN_*` 凭据的沙箱**内执行 `checks_resolved`；
   - **服务端二次硬校验**：`CompleteWorkflowExecute` 在控制面再次解析 `patch_text` 中全部修改文件路径，对照冻结的 `write_scope` / `write_paths`（含禁止 `.git/**`、`..`、绝对路径）与 `checks_resolved` 逐项核对，不合法直接拒收。
3. **调度 / 助理 Agent 复用同一底座**：对于勾选 `allow_dispatch_subissues=true` 的强推理 Agent（如 `codex` / `claude` 绑定的架构主控或阶段 3 Personal Agent），只需为其挂载 [internal/mcp/server.go](../../internal/mcp/server.go) 提供的受控调度 MCP 工具（建草稿/改派/查进度/读知识库，**仍严禁暴露 `approve` 与 `accept` 工具**），即可在同一套外部 Harness 上跑通“强模型动脑拆解调度 → `ds`/CodeBuddy 干活 → 审核 Agent 独立审查”闭环。

---

## 5. Skill 物化与项目知识库隔离合同

参考 Multica 的 `execenv` 实践并守住 BeanAgent 的零污染红线：

1. **不污染业务 Git 提交（兼容 Linked Worktree）**：
   - 凡需物化到磁盘的 `SKILL.md` 与附属文件，优先落盘到 Worker 私有目录 `<state_dir>/runs/<run_id>/skills/<skill_id>/`（权限 `0700`）；
   - 若某外部 Harness 强制要求工作目录内特定路径（如 `.claude/skills/` 或 `.agents/skills/`），因 `git worktree add` 下的 `.git` 为普通文件（直接写 `<worktree>/.git/info/exclude` 会触发 `ENOTDIR`），Daemon 必须基于 `project.WithWorkflowBase` 私有临时仓，通过 **`git rev-parse --git-path info/exclude`** 解析并写入私有临时仓的 `info/exclude`（绝不写用户主仓 `.git`），并在执行结束、生成 `patch_text` 前先移除物化目录再断言 `git status` 零 Skill 污染。
2. **知识库挂载与优先级固定**：
   - 注入上下文严格按优先级排序：**① 业务仓库 `AGENTS.md` / `CLAUDE.md` → ② Agent 挂载的 `Skills` → ③ 项目冻结知识 / Central Brain Top 卡 / `qbase` 选入片段 → ④ Issue 规格与上游已签收 `work_notes`**；
   - 继续沿用 [internal/brain/card.go](../../internal/brain/card.go)（15 卡 / 1536B 红线）、[internal/qbase/vault_unix.go](../../internal/qbase/vault_unix.go)（`openat` + `O_NOFOLLOW` + `Nlink == 1`）与 [internal/workerengine/prefetch.go](../../internal/workerengine/prefetch.go)（开工前一次性预取，零模型查库空转）。

---

## 6. `bean-worker daemon` 完整运行状态机

将 [cmd/bean-worker/main.go](../../cmd/bean-worker/main.go) 当前仅打印列表的 `runDaemon` 升级为完整无人值守守护进程：

```mermaid
flowchart TD
    Boot["1. 启动加载配置\n加载设备票据 + ~/.bean/worker.json\n（可声明多套外部 Harness Runtime）"] --> Reg["2. 注册与保活\nPUT /v2/runtimes/{id} 上报能力与在线心跳\n（仅报非敏感元数据，Key 留本机）"]
    Reg --> Poll["3. 定向拉单循环\nPOST /v2/runtimes/{id}/claim-next\n(无任务按退避间隔等待，支持优雅 SIGTERM 排空)"]
    Poll -->|"claimed=false"| Poll
    Poll -->|"claimed=true"| Prep["4. 启动与准备隔离现场\n调 start/review-start + 拉取 agent-bundle 校验哈希\n+ 建私有临时隔离树 + 落盘 Skills + PrepareTaskBrief"]
    Prep --> Fresh{"5. Freshness Gate\nresume_session.eligible\n且 config_sha256 一致?"}
    Fresh -->|"是 (同 Issue 热续聊)"| Exec["6. 包在 30s 心跳守卫内执行外部 Harness\nRunExecuteWithHeartbeat + 最小环境变量\n+ 流式状态上报 + 阻塞检测"]
    Fresh -->|"否 (新 Issue 或配置已变)"| Clean["清理旧会话指针 -> 开干净会话"] --> Exec
    Exec --> Check["7. 确定性验卷\n清理物化 Skill + CheckWorkflowWriteScope 校验\n+ 无网络剥离凭据沙箱执行 checks"]
    Check --> Outbox["8. 本地原子 Outbox\n先落 sha256 + completion.json\n再 HTTP 指数退避写回控制面"]
    Outbox --> Done["9. 确认回执后留 sha256 墓碑\n回写 native_session_id + 清理临时隔离树"] --> Poll
```

**关键健壮性约定**：
- **并发度可控与目录锁兼容**：每个 `bean-worker daemon` 支持 `--concurrency N`（默认 `1`，按机器算力显式配置）；鉴于现有 [internal/workerengine/once.go](../../internal/workerengine/once.go) 对 `state` 目录持有进程级独占 `flock`，Daemon 必须作为单一进程持有该目录锁并在进程内调度多个独立并发槽（每槽独立临时隔离树与子进程），不得通过并发子调 `RunOnce` 引发目录锁争抢。
- **优雅停机**：收到 `SIGINT`/`SIGTERM` 后停止 `claim-next` 新单，等待在途 Run 写完 Outbox（或在宽限期内落盘退出），同时通过 `PUT /v2/runtimes/{id}` 上报 `status='offline'`（若库中已被 Owner 设为 `disabled` 则保持 `disabled`）。
- **单机多 Runtime 零摩擦启动**：支持读取本机 `~/.bean/worker.json`（例如同一台机器同时声明 `local-claude-ds`、`local-codebuddy`、`local-codex` 三个 Runtime），一条 `bean-worker daemon` 即可同时托管本机全部 Runtime，不再需要手拼 12 个位置参数。

---

## 7. 实施切片拆分与验收门禁（供你确认后逐切片落地）

严格遵循 [AGENTS.md](../../AGENTS.md) “一次解决一个问题”与双子代理复测审查流程，拆分为 4 个独立可验证的后端/Worker 切片（完成后即无缝进入阶段 2 Web 工作台）：

| 切片 | 分支与计划 Slug | 改动范围 | 正常路径验收 | 拒绝 / 失败路径验收 |
| :--- | :--- | :--- | :--- | :--- |
| **切片 1** | `db-runtime-skill-agent` | 新 SQL 迁移、`internal/domain`、`internal/store/postgres`、`internal/control`、`internal/client` | Owner 创建 Skill（`limitedInput`）、Worker 凭 `Device` 票据经 `lockWorkflowDevice` 上报 Runtime（`online`/`offline`）、Owner 停用/启用 Runtime 并创建绑定 Skill 的 Agent 读回 `config_sha256`；更新 Skill 或调整挂载顺序时按偏序锁级联刷新 `config_sha256` | `main` 创建/修改 Agent 或 Skill 返回 `403`；共享 `Bearer worker` 调 Runtime 上报返回 `403`；`config_json` 含敏感键或 `BEAN_*` 被拒；另一设备尝试覆盖已有 `runtime_id` 被拒（`403`/`409`）；`disabled` Runtime 收到 `online`/`offline` 心跳均不覆写 `disabled`；删除被引用的 Skill 或 Agent 返回 `409`；Skill 附件含 `../` 或 NUL 返回 `400`；`read_only=true` 且 `allow_dispatch_subissues=true` 返回 `400` |
| **切片 2** | `issue-agent-assign-and-claim` | `POST .../quick-issues`、`plan_kind`/`CheckWorkflowWriteScope` 全链路透传、双轨准入与 `review-input` 路由、Issue 指派（含单/双侧预锁、`queued` 同步与跨设备检查）、5 处写入 `target_agent_id` 路径外键偏序预锁、`CompleteWorkflowExecute` 具名审核自动入队、`bean_v2_issue_sessions`、两段式 `claim-next`、`RepeatableRead` `agent-bundle`、会话回写、旧 `claim` 屏蔽点名任务、补齐 3 处 Inbox 同事务建单 | 默认 `admitWorkflow == nil` 下，Owner 调 `quick-issues`（含带 `knowledge_manifest` 与带独立设备 `reviewer_agent_id`）建单并重放同键幂等回执（含停用 Agent 后仍能重放原回执）；并发多条 `quick` 与在途 `formal` 方案互不覆盖；绑定目标 Runtime 的 `Device` 完整跑通 `claim-next → start → heartbeat → execute-input-manifest → execute-upstream-patches → agent-bundle → complete`；带 `reviewer_agent_id` 执行完成后同事务自动入队 `review` Run，由另一设备审核 Runtime 跑通 `claim-next → review-start → review-heartbeat → review-input → review-complete` 并生成 `awaiting_accept` Inbox；返工/失联重试新 Run 自动继承 `target_agent_id`；`ready`+`queued` 态改派同步更新 `target_agent_id`；同 Issue 热会话与 Skill 变更失效生效；批准正式方案自动 `resolve` 该项目 `plan_revision <= R` 的计划级 `approval_required`（含跨项目 `dedupe_key` 不互撞）；既有按 `role` 派工与 `formal` 方案全量回归 100% 通过 | `main` 调 `quick-issues` 返回 `403`；`quick-issues` 同键异荷载返 `409 KeyConflict`；`DraftWorkflowPlan` 传 `write_scope='repo_worktree'` 或多 Issue 方案含 `repo_worktree` 被拒（`400`）；`repo_worktree` 补丁改 `.git/*`/`../` 被 `CompleteWorkflowExecute` 与 `CheckWorkflowWriteScope` 拦截；`quick-issues` 或 `assignment`（含单侧改派）中 `assigned_agent` 与 `reviewer_agent` 同设备返 `400`；对无 `plan.Spec.Reviewer` 的 `formal` Issue 配 `reviewer_agent_id` 返 `400`；将 `read_only=true` Agent 指派给可写 Issue（或指派后改成 `read_only=true` 再 `claim-next`）被拒；在途停用 Runtime/Agent 后心跳返 `403`；`agent-bundle` 遇 `agent.config_sha256 != run.agent_config_sha256` 返 `409 Stale`；会话回写跨 `agent_id` 投毒、伪造 `config_sha256`、对 `queued`/`claimed`/`needs_check` 写入或迟到 Attempt 均被拒（`403`/`409`）；共享 `Bearer worker` 或异设备调 Worker 端点返 `403`；旧 `eligible-runs`/`claim`/`review-claim` 不可见/不可抢 `target_agent_id IS NOT NULL`；`main` 降级 `strict -> fast` 或改派在途 `claimed`/`running` Issue 被拒；并发 16 个 Worker 抢 `claim-next` 严格仅 1 个成功；并发 `PUT/DELETE /v2/agents` 与 5 处写 `target_agent_id` 路径压测零 PostgreSQL `40P01` 死锁 |
| **切片 3** | `worker-daemon-loop-and-skills` | `cmd/bean-worker`、`internal/workerengine`、`internal/workercli`、`internal/workspace`（`CheckWorkflowWriteScope` 接入 `captureWorkingDelta`） | 单进程 `bean-worker daemon` 读取 `~/.bean/worker.json` 持 `state` 锁自动登记多套本机 Runtime、拉取点名任务、经 `agent-bundle` 校验哈希后在私有临时仓物化 Skill（`git rev-parse --git-path info/exclude` 兼容 linked worktree，不碰主仓 `.git`）、交卷前移除物化 Skill 并通过 `CheckWorkflowWriteScope` 断言 `git diff` 零污染、走 Outbox 交卷并回写 `native_session_id` | 控制面断网时交付保留在 Outbox，重连补交不重跑；心跳收到拒签时 `defer` 覆盖结果绝不写 Outbox；收到 `SIGTERM` 停止领新单并将 Runtime 上报为 `offline`；多槽并发无 `state` 目录锁争抢；`repo_worktree` 模式下修改普通文件通过而修改 `.git/*` 被 `captureWorkingDelta` 拦截 |
| **切片 4** | `driver-external-harnesses` | `internal/workerengine` 外部 Harness 驱动适配层（`claude` 含 DeepSeek 兼容端点、`codebuddy`、`codex` 独立隔离树编码驱动复用 `app-server` 协议与 `WarmPool`、`opencode`/`pi`/`agy`/`custom`） | 用本地固定桩 CLI 验证各驱动精确参数（`claude --disallowedTools Task,Agent --model ...`、`codebuddy --setting-sources none --model ... --effort ...`、`codex --disable multi_agent`）、`kind='review'` 强制只读、环境变量最小隔离（Provider ENV 生效且无 `BEAN_*`/设备票据）、同 Issue `--resume` 热续聊与 Rework 干净隔离树切换提示、以及交卷前确定性验卷；在实机做一次 `claude`（DeepSeek 兼容端点）与 `codebuddy` 脱敏实测并记录真实参数与延迟 | 外部 Harness 修改越界路径或 `.git/*` 在验卷阶段被拦截不放行；验卷 `checks_resolved` 确认运行在无网络且剥离所有 Provider Key 与 `BEAN_*` 凭据的沙箱中；旧 `native_session_id` 恢复失败自动清零降级新会话；子进程超时/非零退出有界归因报错并必释放并发槽；实测不支持硬裁剪的 CLI 诚实标注 `orchestrator_disable_level='soft'` |

---

## 8. 落地风险自检（前后端 6 问 + 心智防线）

- **后端 1 · 并发与一致性**：全部新增写事务、`quick-issues`、双轨准入、5 处写 `bean_v2_runs.target_agent_id` 路径（防外键隐式 `FOR KEY SHARE` 与 `PUT/DELETE /v2/agents` 构成 `40P01` 死锁）与两段式 `claim-next` 严格遵守扩展后的 PG 全局偏序锁（`bean_v2_thread` → `runtimes(asc)` → `skills(asc)` → `agents(asc)` → `projects(asc)` → `plans/issues/runs/deliveries/issue_sessions/inbox_items`），彻底消除 `skills ↔ agents`、外键行锁、设备吊销与跨项目认领死锁；`agent-bundle` 用 `RepeatableRead + ReadOnly` 单快照杜绝撕裂读；`plan_kind` 拆分唯一索引确保多条并发 `quick` 任务与 `formal` 方案互不踩踏；旧 `eligible-runs`/`claim`/`review-claim` 过滤 `target_agent_id IS NULL`；`issue_sessions` 强校验 `target_agent_id`、`agent_config_sha256`、`r.status` 与最新 Attempt；3 处漏触发 Inbox 均同事务建单且计划级 `dedupe_key` 带 `project_id`。
- **后端 2 · 逻辑与异常闭环**：Worker 执行中若遇网络中断或控制面回包 `UNKNOWN`，严格复用 [internal/outbox/workflow.go](../../internal/outbox/workflow.go) 先落 `sha256` + `completion.json` 再幂等补交，绝不换键重发、绝不因写回失败重跑大模型；`quick-issues` 必带 `idempotency_key` 且先于 Agent 可变态检查重放原回执；双轨准入确保中途停用 Runtime/Agent 在心跳立即拒签停机；严守“外部 Harness 退出码 0 / 模型自述完成 ≠ 任务完成”（必须通过 `CheckWorkflowWriteScope` + 无网络剥离凭据沙箱 `checks` + 控制面二次校验）。
- **后端 3 · 单机资源边界**：`bean_v2_skills.skill_md <= 64 KiB`、`files_json <= 512 KiB`、`bean_v2_agents.system_prompt <= 32 KiB`；Daemon 默认 `concurrency=1` 且每个 Harness 子进程配单次执行超时与退出清理临时隔离树，配合既有 Worktree GC 防磁盘打满；所有模型 API Key / Token 严禁入 PostgreSQL 或 HTTP 响应。
- **前端 1 · 真实操作习惯**：本阶段虽不写 Web 页面，但 API 直接面向阶段 2 Web 工作台的高频操作：`POST .../quick-issues` 一键建单指派（带 `reviewer_agent_id` 自动衔接审核闭环）、`GET /v2/agents` 一次返回 Agent + Runtime 在线态 + 挂载 Skills 摘要（无 N+1 轮询），Issue 直接携带 `assigned_agent_id`、`reviewer_agent_id`、`approval_mode`、`write_scope` 与运行态。
- **前端 2 · 工作流与防破坏**：保留全部既有 `role` 派工、多 Issue `formal` 方案与 `bean` / `bean-worker` CLI 命令向后兼容，不破坏现有单测与自动化脚本；`plan_kind`、`approval_mode`、`write_scope` 均带安全默认值，老方案 `spec_json` 与 `plan.Digest` 字节级零变化。
- **前端 3 · 慢操作与防呆**：`claim-next` 即时返回 `claimed: false` 不阻塞服务端 `http.TimeoutHandler`，由 Worker 按退避间隔轮询；外部 Harness 执行过程按事件增量上报运行态与摘要，超时或恢复失败自动降级/归因报错并必释放并发槽，不留僵尸 `running` 任务。
- **心智防线（Answerability）**：
  - 全文严格区分 `[现有基线]` 与 `[本 Spec 设计]`，未把未实现表写入 `docs/spec/`；
  - 诚实区分外部 Harness 执行期（需访问模型 API，靠私有临时隔离树 + 最小凭据面隔离）与确定性验收期（无网络 + 零凭据沙箱 + 服务端复核），不夸大安全边界；
  - 同一时间仅推进 1 个活跃代码切片，严守编排税熔断规则。

---

## 9. Owner 已拍板决策与开工确认

### 9.1 已确认拍板（2026-12-27）

1. **支持轻活直建直派（`POST /v2/projects/{project_id}/quick-issues`）**：对齐 Multica 日常建单体验，后端以 `plan_kind = 'quick'` 单任务自动批准容器承接（与正式多 Issue 方案互不覆盖，带 `idempotency_key` 防重），缺省 `write_scope = 'repo_worktree'`（仍隔离在私有临时树且严禁修改 `.git/**` / `..`），也支持按需显式收窄 `write_paths`。
2. **直接复用外部成熟 Harness**：不自研内置 Go DeepSeek Tool-Calling 循环；统一由 `ExecutionDriver` 托管外部 CLI（如用 `claude` 接 DeepSeek Anthropic 兼容端点跑 DeepSeek，同时原生支持 `codebuddy`、`codex`、`opencode`、`pi`、`agy`、`custom`），模型凭据与端点配置仅存 Worker 本机环境/配置，绝不入库。

### 9.2 待确认后即可启动编码

- 请确认上述 **4 个实施切片顺序**（`切片 1 db-runtime-skill-agent` → `切片 2 issue-agent-assign-and-claim` → `切片 3 worker-daemon-loop-and-skills` → `切片 4 driver-external-harnesses`）；你点头后，我将立即从 **切片 1** 起独立建分支开工，每片严格走完「自测 → 独立测试子代理复测 → 独立审查子代理评审」闭环。
