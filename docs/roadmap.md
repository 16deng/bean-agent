# BeanAgent 路线图（Roadmap）

> 源码基线：`master` @ `4edb66e5`（PR #247 `pr9/stage3-inbox`）；文档治理基线：`KB-01` @ `d79e41e3`。本页记录产品定位、已完成里程碑、新确认的演进阶段与退出条件；具体设计、接口与实施切片归 [docs/planning/](planning/README.md)，候选债点归 [docs/backlog.md](backlog.md)，现行已生效契约归 [docs/spec/](spec/README.md)，源码索引见 [.dev/Index.md](../.dev/Index.md)。

## 1. 产品定位与演进共识（2026-12-27 拍板）

BeanAgent 定位为 **可自由编排的多 Agent 异步工程工作台 + 个人助理底座**：

- **阶段演进主线**：
  1. **体验先对齐 Multica**：以 `Project` + `Issue / Sub-issue`（父子任务与 DAG 依赖）+ **具名 Agent 点名指派** + **可挂载 Skills** + **项目知识库**为核心交互模型，并提供轻量本地 Web 工作台承接看板、Agent/Skill 编排、6 类决策 Inbox 与 Split Diff 一键签收；
  2. **再生长出 Personal Agent 形态**：作为跨 Project 作用域的顶层常驻主控 Agent，复用同一套 `Agent + Skills + 知识库 + 受控调度工具` 原语，把自然语言需求拆解成具体项目的 Issue 树并指派给专业执行 Agent。
- **平台化原则（不写死内置角色与流程）**：平台提供 `Runtime`、`Skill`、`Agent`、`Project/Issue`、`Knowledge`、`Gate` 等可组合原语，由用户自由编排（例如强推理模型如 Neon xhigh 负责需求分析/任务拆解/调度，高性价比模型如 DeepSeek API / CodeBuddy 负责编码或专职审查），同时提供开箱即用的推荐模板降低冷启动门槛。
- **确定性 Harness 与可靠性护城河（完整保留）**：三角色解耦（`bean`、`bean-server`、`bean-worker`）、方案版本与 SHA-256 冻结（支持 `fast` / `strict` 可选开关）、独立 Worktree 与无网络沙箱检查、30s 心跳防失租、本地原子 Outbox 补交、并发手改冲突自动切分支、Central Brain 乐观锁跨机同步、`qbase` POSIX 安全知识读取，以及禁用底层 CLI 原生 orchestrator（调度权收口在 BeanAgent 平台层）。

## 2. 已合入基线（截至 `master` @ `4edb66e5`）

- **Stage 1（PR #238 ~ #242）**：合入 [architecture-v3.md](architecture-v3.md)；彻底清理 `v1` ledger 路由/旧表及 10 项旧原型包/包装二进制；拆出三角色二进制（`bean` 与 `bean-worker` 均零 `pgx/v5`）与 `~/.bean/profile.json`；落地四态 TUI、分层状态探测与防抖、Central Brain 记忆卡/提炼/待审队列、目录写锁与 worktree GC。
- **Stage 2（PR #243 ~ #246）**：落地 `bean-worker` Headless PTY 与状态心跳（`bean_v2_run_status`）、SSH 直连 PTY 接管、乐观锁 Central Brain 中央同步（`bean_v2_brain`）与 [docker-compose.yml](../docker-compose.yml) 单机栈、Worker 任务预取 / 纯 HTTP 写回重试 / 单槽零上下文 `WarmPool`。
- **Stage 3a（PR #247）**：落地 `inbox_items` 6 类决策白名单、活跃去重部分唯一索引、Smart Snooze 与部分工作流同事务建单。
- **在途分支（未合入 `master`）**：`pr10/stage3-steers`（`run_steers` 队列与 Worker WAL 防重注）与 `docs/repo-kb-and-openspec`（`KB-01` `.dev/` LLM Wiki 与 OpenSpec 骨架）。

## 3. 新四阶段演进路线与退出条件

### 阶段 1 · 具名 Agent、Runtime、Skills 与 Daemon 自动执行闭环（当前首要设计）

> 详细设计 Spec（Schema / API / 驱动 / 状态机 / 切片）：[agent-runtime-skills-daemon.md](planning/agent-runtime-skills-daemon.md)

- **目标**：把底层从“抽象 `role` 公海抢单 + 半截 `daemon`”升级为对齐 Multica 心智的“**Runtime 自动登记 → 具名 Agent（固定模型 + 思考强度 + Skills + 禁原生编排）→ `quick-issues` / 正式方案点名指派 → `bean-worker daemon` 自动拉单执行 + 热会话保鲜 + Outbox 交卷**”，直接复用外部成熟 Harness（如 **Claude Code 接 DeepSeek 兼容端点**、**CodeBuddy CLI**、**Codex AppServer**、**OpenCode / Pi / Custom**）。
- **退出条件**：
  1. `bean_v2_runtimes`、`bean_v2_skills`、`bean_v2_agents`、`bean_v2_agent_skills`、`bean_v2_issue_sessions` 迁移落地，完全向后兼容既有 `bean_v2_plans` / `bean_v2_issues` / `bean_v2_runs`；
  2. 用户可创建不同专职 Agent（如架构/调度 Agent、DeepSeek 开发 Agent、独立审核 Agent）并挂载 `SKILL.md` 技能包；
  3. Issue 支持点名指派 `assigned_agent_id`、`quick-issues` 单任务直建直派与 `fast`/`strict` 审批开关；同 Issue 内自动续热会话，配置/Skill 变更触发 `config_sha256` 失效重开，跨 Issue 默认干净上下文不串味；
  4. `bean-worker daemon` 真实跑通「自动登记 Runtime → 定向拉单 → Worktree 隔离 + Skill 物化不污染 `git diff` → 预取上下文 + 知识库注入 → 禁原生编排执行 → 心跳/Outbox 写回」闭环；
  5. 补齐 `workflow_plan.go`（`approval_required`）、`workflow_loss.go`（失联 `run_failed`）与 `workflow_review_completion.go`（审查通过转 `awaiting_accept`）的同事务 Inbox 触发。

### 阶段 2 · 轻量本地 Web 工作台（对齐 Multica 开发体验）

- **目标**：不再让 2,938 行黑框 TUI 硬扛项目管理与 Diff 审阅；为 `bean-server` 配一个零 Electron、默认仅监听 `127.0.0.1` 的轻量 Web 工作台，承接高频编排与审阅体验。
- **核心页面**：Projects 与 Issue/子任务树看板、Agents & Runtimes 编排页、Skills 技能库管理、6 类决策 Inbox、GitHub 风格 Split Diff 一键签收与返工评注、项目知识库（Brain / `qbase`）挂载视图、远端阻塞任务一键复制/触发 `ssh -t host bean-worker attach <session>`。
- **退出条件**：零手写 JSON/Token 配置流程，开发者打开浏览器即可完成「建项目挂知识库 → 配 Agent 挂 Skill → 派 Issue 给 DeepSeek/CodeBuddy → 看流式日志与 Split Diff → 一键签收或打回返工」全流程。

### 阶段 3 · Personal Agent 个人助理形态（跨项目总控）

- **目标**：复用阶段 1 与阶段 2 的同一套原语，在 Web 工作台新增常驻 Personal Agent 对话入口（`scope='global'`），作为用户的个人技术助理。
- **核心能力**：跨项目读取进度、6 类决策 Inbox 与授权知识库；将自然语言需求与你讨论澄清后，通过受控平台工具直接拆解为目标项目下的父子 Issue 树并点名指派给对应专职 Agent；始终严守“主控/助理不拥有替 Owner 审批高风险方案或自动签收的越权工具”。
- **退出条件**：能在个人助理对话窗中完成「口语提需求 → 检索项目知识库 → 拆解子任务并指派给开发/审核 Agent → 汇总回报待签收 Inbox」端到端演示。

### 阶段 4 · PR 闭环、终端底座收口与长期治理

- **目标**：补齐 `issue_prs`（GitHub ETag 轮询防乱序）、`qbase` 自动章节切块与归档、`systemd`/`launchd` 自启；同步推进 [docs/backlog.md](backlog.md) 中的 `internal/mux` P0 终端止血、`README.md` 对齐与 `bean-server` 过渡子命令剥离。

## 4. 阶段间依赖与待决项

- **已确认决策**：
  - 交互形态采用「**轻量本地 Web 工作台（对齐 Multica） + 无头 `bean-worker daemon` + 按需 SSH 接管真终端**」；
  - **直接复用外部成熟 Harness**（不自研内置大模型 Tool-Calling 循环）：首批重点打通 **Claude Code（兼跑 DeepSeek Anthropic 兼容端点）**、**CodeBuddy CLI** 与 **Codex AppServer**，并兼容 OpenCode / Pi / Antigravity (`agy`) / Custom CLI；模型凭据仅存 Worker 本机环境/配置，绝不入库；
  - 支持 `POST /v2/projects/{project_id}/quick-issues` 日常单任务直建直派（与正式多 Issue 方案互不覆盖）。
- **仍保留在后续切片拍板的次级决策**：
  - `internal/mux` 交互式 TUI 在 Web 工作台落地后，是仅止血 P0 作为轻量终端备用，还是进一步缩减为纯 Worker Headless PTY + SSH Attach 模块；
  - 客户端是否额外投入支持 macOS 原生 PTY，或明确聚焦 Linux / WSL 运行端 + 跨平台 Web 前端。
