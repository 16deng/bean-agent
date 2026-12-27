# 活跃变更与迭代规范（OpenSpec Planning）

> 返回总索引：[../../.dev/Index.md](../../.dev/Index.md) ｜ 路线图：[../roadmap.md](../roadmap.md) ｜ 现行真源：[../spec/README.md](../spec/README.md) ｜ 归档库：[archive/README.md](archive/README.md)

本目录对应 OpenSpec 的**活跃变更区**，与现行真源 [docs/spec/](../spec/README.md) 分离维护，配合 [AGENTS.md](../../AGENTS.md) 执行单闭环工程交付。

## 1. 最小文档分工

| 入口 | 唯一职责 |
| :--- | :--- |
| [docs/roadmap.md](../roadmap.md) | 长期目标、推进顺序与阶段退出条件；不复制具体任务流水 |
| [docs/backlog.md](../backlog.md) | 候选与轻量债务；转入计划后仅保留指针 |
| [docs/spec/](../spec/README.md) | 现行稳定系统契约（Living Specs） |
| `docs/planning/<kebab-slug>.md` | 活跃变更的目标、边界、验收条件、落地风险自检、验证证据与交接 |
| [docs/planning/archive/](archive/README.md) | 已验收收口的历史计划（带 `YYYY-MM-DD-` 日期前缀），不作现行真源 |
| [docs/reviews/](../reviews/README.md) | 带固定 SHA 与实测证据的冻结评审记录 |
| [.dev/](../../.dev/Index.md) | LLM Wiki：供 AI 与开发按需展开的模块地图与追代码入口 |

## 2. 命名与收口归档（Slug + 归档日期）

1. **立项**：使用语义 `kebab-slug` 建单文档 `docs/planning/<kebab-slug>.md`（或专题目录 `docs/planning/<kebab-slug>/plan.md`），避免多人/多 Agent 并行撞号。
2. **执行与双子代理闭环**：按 [AGENTS.md](../../AGENTS.md) 在独立分支提交候选改动，完成自测 → 独立测试子代理复测 → 窄 PR → 独立审查子代理评审。
3. **回写真源**：验收通过后，先将稳定的契约、路由、状态机或 UX 规则回写到 [docs/spec/](../spec/README.md) 与 [.dev/tech/](../../.dev/tech/Index.md)。
4. **日期归档**：回写完成后将计划重命名为 `YYYY-MM-DD-<kebab-slug>.md` 迁入 [docs/planning/archive/](archive/README.md)，并从下方活跃列表移出。

## 3. 每份活跃计划必填：《落地风险自检》（前后端 6 问 + 心智防线）

开工或进入评审前，必须在计划中逐条正面回答以下问题，禁止用“无影响”敷衍：

- **后端 1 · 并发与一致性**：多端并发、同键重放或并发状态写是否遵守 PG 全局偏序锁与唯一索引？业务状态与 `inbox_items` 是否同事务提交？
- **后端 2 · 逻辑与异常闭环**：断网、超时、心跳拒签或 `UNKNOWN`（状态不明）如何对账兜底？是否严守“状态不明不换键重发 / 不重注 PTY 字节”、“退出码 0 ≠ 完成”？
- **后端 3 · 单机资源边界**：scrollback、HTTP Body、知识预算、worktree GC 与日志轮转如何封顶？
- **前端 1 · 真实操作习惯**：高频动作是否一屏直达、退出是否完整恢复终端、快捷键文案是否动态匹配配置？
- **前端 2 · 工作流与防破坏**：是否破坏原生终端习惯（复制、滚轮、快捷键）？有变更时过渡提示是什么？
- **前端 3 · 慢操作与防呆**：远端轮询、同步、SSH 失败或 30s 审查超时时是否有清晰 Loading / 错误停留 / 重试且报错必释锁？
- **心智防线（Answerability）**：
  - 区分「源码核对 / 实测观察 / 推断 / 待确认」；
  - 关键改动通过“撤回修复用例会红”反证检验与合并前自测；
  - **编排税熔断**：若有超过 1 个未完成端到端 Dogfooding 签收的活跃功能切片，暂停新开并发功能 PR。

## 4. 当前活跃计划

- [repo-kb-and-openspec.md](repo-kb-and-openspec.md)：建立仓内 `.dev/` LLM Wiki 与 OpenSpec 文档治理骨架（闭环 `KB-01`，工程验收通过待合入 `master`）。
- [agent-runtime-skills-daemon.md](agent-runtime-skills-daemon.md)：阶段 1 详细设计 Spec——`Runtime`、`Skill`、具名 `Agent` 点名指派、`quick-issues` 单任务直建、外部 Harness 复用驱动（Claude/DeepSeek 兼容端点、CodeBuddy、Codex、OpenCode 等）与 `bean-worker daemon` 自动执行闭环（闭环 `SPEC-01`，叠层基于 `KB-01`，待 Owner 确认切片后开工）。

> 注：`pr10/stage3-steers`（`run_steers` 队列与 Worker WAL）在 `docs/planning/` 体系建立前已独立起草分支，待合入 `master` 时补齐 `docs/spec/workflow-and-inbox.md` 回写。
