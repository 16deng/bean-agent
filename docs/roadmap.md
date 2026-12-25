# BeanAgent 路线图（Roadmap）

> 源码基线：`master` @ `4edb66e5`（PR #247 `pr9/stage3-inbox`）。本页记录产品定位、已完成里程碑、阶段退出条件与下一阶段重点；具体任务状态归 [docs/planning/](planning/README.md)，候选与轻量债点归 [docs/backlog.md](backlog.md)，现行稳定契约归 [docs/spec/](spec/README.md)，源码索引见 [.dev/Index.md](../.dev/Index.md)。

## 1. 产品定位与架构基准

BeanAgent 是面向个人与极客开发者的 **Terminal-First 多机异步 Agent 编排工作台**（设计总纲见 [architecture-v3.md](architecture-v3.md)）。

- **三角色解耦**：收束为 `bean`（轻客户端，零 `pgx/v5`）、`bean-server`（常驻控制面，独占 PostgreSQL）、`bean-worker`（跨机执行器，零 `pgx/v5`）。
- **核心护城河**：方案版本与 SHA-256 冻结、多步骤 DAG 接力、无网络沙箱检查、幂等派工、租约心跳与失联巡检、本地原子 Outbox 断线补交、并发手改切分支、以及跨会话/跨机器 Central Brain 记忆同步。
- **治理红线**：遵循 [AGENTS.md](../AGENTS.md) 单闭环交付与双子代理复测审查；按 OpenSpec 规则分离「现行真源 `docs/spec/`」与「活跃变更 `docs/planning/`」。

## 2. 已合入基线（截至 `master` @ `4edb66e5`）

- **Stage 1（PR #238 ~ #242）**：合入 v3 架构总纲；彻底清理 `v1` ledger 路由/旧表及 10 项旧原型包/包装二进制；拆出三角色二进制与 `~/.bean/profile.json`（`bean login` / `bean doctor`）；落地四态 TUI、分层状态探测与防抖、Central Brain 记忆卡/提炼/待审抽屉、目录写锁与 worktree GC。
- **Stage 2（PR #243 ~ #246）**：落地 `bean-worker` Headless PTY 与状态心跳（`bean_v2_run_status`）、SSH 直连 PTY 接管与侧栏远端状态、乐观锁 Central Brain 中央同步（`bean_v2_brain`）与 [docker-compose.yml](../docker-compose.yml) 单机栈、Worker 任务预取 / 纯 HTTP 写回重试 / 单槽零上下文 `WarmPool`。
- **Stage 3a（PR #247）**：落地 `inbox_items` 6 类决策白名单、活跃去重部分唯一索引、Smart Snooze 与部分工作流同事务建单。
- **在途分支（未合入 `master`）**：`pr10/stage3-steers`（`run_steers` 队列与 Worker WAL 防重注）已独立开发推送，待评审验收后合入。

## 3. 四条主线与阶段退出条件

### 3.1 工程治理与体验止血（优先于新表叠加）

- **目标**：消除“后端强、前台破”的结构失衡，把日常敲 `bean` 跑原生 CLI 的体验拉到不输裸终端，并让仓内文档与代码保持零漂移。
- **退出条件**：
  1. `.dev/` LLM Wiki 与 OpenSpec 骨架落地且通过 `ci/check_docs.py`；
  2. [2026-12-25 基线体检](reviews/2026-12-25-repo-and-ux-baseline.md) 中的 P0 终端硬伤（退出泄漏 raw mode、`^G` 假提示、鼠标粘包与复制失效、`statusMsg` 闪失、Daemon 编辑器阻塞）全部修复并固化为真实 PTY 回归门禁；
  3. [README.md](../README.md) 与 [scripts/try-coding.sh](../scripts/try-coding.sh) 对齐三角色架构，补齐 `.gitattributes` 消除 WSL CRLF 噪音。

### 3.2 端到端无人值守闭环（Stage 2/3 收口）

- **目标**：让后台多机异步执行与 6 类决策 Inbox 形成完整可狗食（Dogfooding）闭环。
- **退出条件**：
  1. [cmd/bean-worker/main.go](../cmd/bean-worker/main.go) 的 `daemon` 从只读轮询升级为「轮询 → `claim` → `run-pty` + Outbox 补交」自动抢单循环；
  2. 补齐 `workflow_plan.go`（`approval_required`）、`workflow_loss.go`（失联 `run_failed`）与 `workflow_review_completion.go`（审查通过转 `awaiting_accept`）同事务写入 `inbox_items`；
  3. 控制面 `/v2/projects/{project_id}/inbox` 接入用户界面（与本地 Brain 待审记忆清晰区隔）；
  4. `cmd/bean-server` 剥离残留客户端子命令并解除对 `internal/mux` 的依赖。

### 3.3 Stage 3 协作与运行中纠偏

- **目标**：合入并接通 `run_steers`（行锁上限 + Fail-Open + WAL 防重注）与 `model` / `reasoning_effort` 元数据透传。
- **退出条件**：并发纠偏严格放行上限内条目、崩溃重启绝不重注已写字节；`model` / `reasoning_effort` 纳入幂等摘要并按 Harness 声明式参数透传。

### 3.4 Stage 4 交付、PR 闭环与知识沉淀

- **目标**：实现快慢双轨一步 Apply 与敏感路径升轨、`issue_prs`（GitHub ETag 条件轮询与不可逆防乱序）、`qbase` 章节切块与自动归档、`systemd` / `launchd` 自启。
- **退出条件**：乱序事件不回退 `merged`；新 `head_sha` 复发 CI 失败可重建 Inbox；合盖过夜执行两步 DAG 依赖任务，次日一键审阅签收并自动释放下游。

## 4. 待 Owner 拍板的架构决策（意图债）

以下方向性问题不设默认假设，由项目 Owner 明确后再启动对应重构切片：

1. **交互形态**：长 Diff 审阅与 6 类决策 Inbox 是死磕纯终端（换工业级 VT + 单元格 Diff 渲染），还是采用「极简终端 + 本地 `127.0.0.1` 轻 Web 审阅页」混合形态，抑或交由外部复用器（`tmux`/Herdr）？
2. **目标平台**：客户端明确锚定 Linux / WSL，还是抽离 `internal/mux` 为 `unix` 真正支持 macOS？
3. **`bean-server` 收口窗口**：在端到端闭环切片立刻剥离旧客户端子命令，还是标 deprecated 延至 Stage 4？
