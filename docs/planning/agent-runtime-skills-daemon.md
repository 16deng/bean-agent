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
    -- 规范化计算 (runtime_id, model, reasoning_effort, system_prompt, flags, 绑定 skills 的 content_sha256)
    -- 任一变更即刷新 config_sha256，用于 Freshness Gate 自动作废过时热会话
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
    native_session_id text NOT NULL CHECK (char_length(btrim(native_session_id)) BETWEEN 1 AND 256),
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
ALTER TABLE inbox_items
    ALTER COLUMN issue_id DROP NOT NULL,
    ADD COLUMN plan_revision int CHECK (plan_revision >= 1),
    ADD CONSTRAINT inbox_items_plan_fk
        FOREIGN KEY (project_id, plan_revision)
        REFERENCES bean_v2_plans(project_id, revision) ON DELETE CASCADE,
    ADD CONSTRAINT inbox_items_target_check CHECK (
        (kind = 'approval_required' AND (issue_id IS NOT NULL OR plan_revision IS NOT NULL))
        OR (kind <> 'approval_required' AND issue_id IS NOT NULL)
    );
```

**向后兼容说明**：
- 现有 `bean_v2_issues.role` 完整保留。当 `assigned_agent_id IS NULL` 时，沿用原有按 `role` 匹配的逻辑；当 `assigned_agent_id IS NOT NULL` 时，Run 入队即冻结 `target_agent_id`、`model_snapshot`、`reasoning_effort_snapshot` 与 `agent_config_sha256`，仅允许绑定该 `agent.runtime_id` 且设备一致的 Worker 认领（真正实现“点名派给谁，就谁来干”）。
- 审查防自审铁律自动延续：当配置了 `reviewer_agent_id` 时，由数据库约束与业务逻辑双校验 `reviewer_agent_id <> assigned_agent_id`；`strict` 模式下继续强制执行设备与审查设备隔离。
- `inbox_items` 同步兼容：`DraftWorkflowPlan` 阶段 `bean_v2_issues` 尚未物化，切片 2 同步扩展 `domain.InboxItem` 与 `createInboxItemTx` 支持可选 `PlanRevision`（`approval_required` 允许以 `plan_revision` 替代 `issue_id` 建单，其余 5 类仍强要求 `issue_id NOT NULL`）。

---

## 3. HTTP API 契约（`internal/control`）

沿用 [pg-lock-order.md](../../.dev/tech/pg-lock-order.md) 全部安全红线：默认 `127.0.0.1` loopback 监听、`DisallowUnknownFields` 严格反序列化、请求体上限、全局偏序锁（`bean_v2_thread` → `bean_projects` → 具体实体）。

| 领域 | 方法与路径 | 角色权限 | 语义与幂等 / 校验规则 |
| :--- | :--- | :--- | :--- |
| **Runtime 上报** | `PUT /v2/runtimes/{runtime_id}` | worker / `Device` | Worker 启动及周期心跳幂等 upsert 本机 Runtime（从 `Device` 票据提取可信 `device`，**绝不信任请求体中的 device 字段**）；更新 `capabilities_json`、`orchestrator_disable_level`、`last_seen_at` |
| **Runtime 查询** | `GET /v2/runtimes` | owner / main | 列出全部已登记 Runtime 及在线态（超过 90s 未心跳视图投影为 `offline`） |
| **Skill 管理** | `PUT /v2/skills/{skill_id}` · `DELETE /v2/skills/{skill_id}` | 仅 owner | 幂等创建/更新 `SKILL.md` 与受限附件（校验相对路径、无 `..`、无 NUL），自动重算 `content_sha256` 并级联刷新绑定该 Skill 的所有 Agent 的 `config_sha256`；有 Agent 绑定时拒绝 `DELETE`（`409`） |
| **Skill 查询** | `GET /v2/skills` · `GET /v2/skills/{skill_id}` | owner / main | 列出/查看技能包详情 |
| **Agent 管理** | `PUT /v2/agents/{agent_id}` · `DELETE /v2/agents/{agent_id}` | 仅 owner | 幂等创建/更新具名 Agent（强校验 `runtime_id` 存在、模型名合法、绑定的 `skill_ids` 全部存在、计算 `config_sha256`）；`read_only=true` 时禁止设置 `allow_dispatch_subissues=true` |
| **Agent 查询** | `GET /v2/agents` · `GET /v2/agents/{agent_id}` | owner / main | 返回 Agent 配置、绑定 Runtime 在线状态与已挂载 Skill 摘要 |
| **Issue 点名指派** | `PATCH /v2/projects/{project_id}/issues/{issue_id}/assignment` | owner / main | 更新 `assigned_agent_id`、`reviewer_agent_id`、`approval_mode`（`main` 仅在 `allow_dispatch_subissues` 授权范围内可改派，且严禁将 `strict` 降级为 `fast`） |
| **定向拉单（Daemon）** | `POST /v2/runtimes/{runtime_id}/claim-next` | worker / `Device` | 校验票据设备 == `runtime.device` 且 Runtime 为 `online`；在单事务内按 FIFO 查找 `target_agent_id` 属于该 Runtime 的最早一条 `queued` Run，原子置为 `claimed`，并一次性返回 **执行所需完整执行包**：`Run`、`Issue`、`Agent` 快照、挂载 `Skills` 列表、以及有效的 `resume_session_id`（仅当 `bean_v2_issue_sessions.config_sha256 == run.agent_config_sha256` 时下发！） |
| **会话锚点回写** | `PUT /v2/projects/{project_id}/issues/{issue_id}/sessions/{agent_id}` | worker / `Device` | 执行完成或每轮结束后上报最新 `native_session_id` 与本次 `config_sha256`，供同 Issue 后续追问/返工热续聊 |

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
| **`deepseek_api`**<br>（主力干活推荐） | **内置极薄 Go Tool-Calling 执行器**（直连 DeepSeek / OpenAI 兼容 HTTP API，零外部 CLI 进程启动） | 请求体固定 `model`（如 `deepseek-chat` / `deepseek-reasoner`）；支持自定义 `DEEPSEEK_BASE_URL` 与本机 `DEEPSEEK_API_KEY` | **`hard`（物理不存在）**：内置工具集只提供 `read_file` / `write_file` / `edit_file` / `list_files` / `run_command`（只读 Agent 仅给读工具），**压根不注册任何 sub-agent 工具** | HTTP/2 Keep-Alive 连接池常驻；按 `(issue_id, agent_id)` 将对话历史保存在 Worker 本地私有目录，同 Issue 续聊直接复用稳定前缀吃满 DeepSeek Context Caching；`config_sha256` 变更立刻丢弃旧历史 | 直接拼接进稳定 System Prefix（位于仓库 `AGENTS.md` 之后、任务背景之前），不污染仓库文件 |
| **`codebuddy`**<br>（主力 CLI 支持） | 托管本机 `codebuddy` CLI（沿用 [workspace-codebuddy-worker.md](../workspace-codebuddy-worker.md) 实战经验） | 固定传 `--model <model>` 与 `--effort <effort>`；沿用本机已登录态或 `CODEBUDDY_API_KEY` / `CODEBUDDY_AUTH_TOKEN` | **`tool_filter`**：固定传 `--setting-sources none` 关闭用户/项目外部 hooks 与后台任务，并以最小受控工具集启动，禁用原生子任务编排 | 同 Issue 传原生会话恢复标志并经 `config_sha256` Freshness Gate 校验；若恢复失败自动清旧 `session_id` 无感重开 | 物化到独立只读技能目录并通过系统提示/受控路径引用，同时确保不进入 Worktree `git diff` |
| **`codex`** | 复用 [internal/adapter/codex/session.go](../../internal/adapter/codex/session.go) `codex app-server` + [warm_pool.go](../../internal/workerengine/warm_pool.go) | `-c model=<model>` + `-c model_reasoning_effort=<val>`（`max -> xhigh`） | **`hard`**：沿用既有 `--disable multi_agent` 硬禁用原生多 Agent | 进程级单槽无上下文 `WarmPool`（`thread/start` 与 `turn/start` 分离）；同 Issue 复用 `thread_id` | 通过受控开发者指令 + Worktree 外只读技能目录注入 |
| **`claude` / `agy` / `custom`** | 托管原生 CLI（参考 [internal/mux/harness.go](../../internal/mux/harness.go) `HarnessProfile`） | 按 Profile 声明传 `--model` / `--effort` | **`tool_filter` / `soft`**：Claude Code 传 `--disallowedTools Task,Agent`；未知 `custom` CLI 诚实标 `soft` | 支持 `--resume <session_id>` 的 CLI 经 Freshness Gate 续聊；不支持则走新进程 | 按工具约定物化至 Worktree 排除路径（`.git/info/exclude` 登记），提交补丁前自动剔除 |

### 4.1 为什么强烈建议给 `deepseek_api` 做内置极薄 Go 执行器？

1. **零冷启动、真常驻热**：没有 Node.js/第三方 CLI 启动的 3～10 秒冷启动开销，HTTP 长连接一直热着。
2. **物理级禁用套娃**：工具表 100% 由 Go 代码白名单控制，干活的 `ds` 绝不可能偷偷调子 Agent 或绕过写路径白名单（`write_paths` 甚至可以在 `write_file` / `edit_file` 工具层就**实时拦截**，不用等跑完交卷才报错！）。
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
- **并发度可控**：每个 `bean-worker daemon` 支持 `--concurrency N`（默认 `1`，按机器算力显式配置），每个并发槽使用独立 Worktree 与独立子进程，绝不共享工作目录。
- **优雅停机**：收到 `SIGINT`/`SIGTERM` 后停止 `claim-next` 新单，等待在途 Run 写完 Outbox（或在宽限期内落盘退出），同时将本机 Runtime 状态显式上报为 `offline`。
- **单机零摩擦启动**：支持读取本机 `~/.bean/worker.json`（含本机配置的多个 Runtime，如同时挂 `deepseek_api` 和 `codebuddy`），一条 `bean-worker daemon` 即可同时托管本机全部 Runtime，不再需要手拼 12 个位置参数。

---

## 7. 实施切片拆分与验收门禁（供你确认后逐切片落地）

严格遵循 [AGENTS.md](../../AGENTS.md) “一次解决一个问题”与双子代理复测审查流程，拆分为 4 个独立可验证的后端/Worker 切片（完成后即无缝进入阶段 2 Web 工作台）：

| 切片 | 分支与计划 Slug | 改动范围 | 正常路径验收 | 拒绝 / 失败路径验收 |
| :--- | :--- | :--- | :--- | :--- |
| **切片 1** | `db-runtime-skill-agent` | 新 SQL 迁移、`internal/domain`、`internal/store/postgres`、`internal/control`、`internal/client` | Owner 创建 Skill、Worker 上报 Runtime、Owner 创建绑定 Skill 的 Agent 并读回 `config_sha256`；更新 Skill 时级联刷新关联 Agent 的 `config_sha256` | `main` 尝试创建/修改 Agent 或 Skill 返回 `403`；`Device` 伪造他人 `device` 上报 Runtime 被拒；删除仍被 Agent 引用的 Skill 返回 `409`；Skill 附件含 `../` 或 NUL 字节返回 `400`；`read_only=true` 与 `allow_dispatch_subissues=true` 组合返回 `400` |
| **切片 2** | `issue-agent-assign-and-claim` | Issue 指派接口、`bean_v2_issue_sessions`、`POST /v2/runtimes/{id}/claim-next`、补齐 3 处 Inbox 同事务建单 | 点名指派给 `dev-ds` 后，仅绑定 `local-deepseek` 的 Worker 能 `claim-next` 领到该单；同 Issue 二次派工/返工在配置未变时返回 `resume_session.eligible=true`；配置或 Skill 变更后自动返回 `eligible=false`；既有按 `role` 派工的全量回归 100% 通过 | 另一台设备/Runtime 调 `claim-next` 领不到点名给 `dev-ds` 的任务；`offline` Runtime 或已吊销设备返回 `403`/`409`；并发 16 个 Worker 同时 `claim-next` 同一单严格仅 1 个成功；独立审查通过转 `awaiting_accept`、草稿待批、失联扫描均同事务建出对应 Inbox 且不重复刷屏 |
| **切片 3** | `worker-daemon-loop-and-skills` | `cmd/bean-worker`、`internal/workerengine`、`internal/workercli` | 一条 `bean-worker daemon` 自动登记 Runtime、拉取点名任务、在独立 Worktree 跑固定测试命令、物化 Skill 并在结束后验证 `git diff` 零 Skill 污染、走 Outbox 交卷并回写 `native_session_id` | 模拟控制面断网时交付保留在 Outbox，重连自动补交且不重跑执行器；心跳收到控制面拒签时 `defer` 覆盖结果绝不写 Outbox；收到 `SIGTERM` 停止领新单并将 Runtime 置 `offline` |
| **切片 4** | `driver-deepseek-api-and-codebuddy` | `internal/workerengine` 新增 `deepseek_api` 极薄执行器与 `codebuddy` 驱动 | 用本地 Mock OpenAI/DeepSeek HTTP Server 跑通 `deepseek_api` 多轮工具调用、同 Issue 历史续聊与 `write_paths` 实时拦截；用固定桩脚本验证 `codebuddy` 正确传递 `--model`/`--effort`/`--setting-sources none` 与 Skill 路径；并在真实环境留一次脱敏实测延迟记录 | `deepseek_api` 试图写白名单外文件或执行越界路径时工具层直接返回拒绝错误；API 超时或 5xx 走有界重试并在超限后清晰报错归因；`codebuddy` 旧会话恢复失败时自动清 `session_id` 无感降级重开 |

---

## 8. 落地风险自检（前后端 6 问 + 心智防线）

- **后端 1 · 并发与一致性**：`claim-next` 与 `bean_v2_issue_sessions` 严格遵守既有 PG 全局偏序锁（`bean_v2_thread` → `bean_projects` → `FOR UPDATE OF i, r`），避免与 `workflow_claim.go` / `workflow_loss.go` 产生死锁；Skill 更新级联重算 `config_sha256` 在单事务内按 `agent_id` 升序加锁；`approval_required`、失联 `run_failed` 与审查通过 `awaiting_accept` 均与状态变更同事务写入 `inbox_items`。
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
2. **`deepseek_api` 内置执行器的默认安全上限**：单次 Run 最多工具调用轮次设 `30` 轮、单次命令超时 `120s`，以及是否允许在 `fast` 模式下开放全仓库写入（仍隔在独立 Worktree 里，绝不碰你当前手改分支）？
3. **本阶段 4 个切片的推进节奏**：是否认可按 `切片 1（DB/API）→ 切片 2（指派/拉单/Inbox 补全）→ 切片 3（Daemon 闭环与 Skill 物化）→ 切片 4（DeepSeek API + CodeBuddy 驱动）` 逐个闭环推进，每片双子代理验收后再进下一片？
