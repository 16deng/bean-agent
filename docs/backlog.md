# BeanAgent Backlog

> 本页持有候选事项与轻量债务。收录不等于承诺；需要多步实施或独立验收时转入 `docs/planning/<kebab-slug>.md`，本页只留指针。路线图见 [roadmap.md](roadmap.md)，基线审计证据见 [2026-12-25 基线体检](reviews/2026-12-25-repo-and-ux-baseline.md)。

## 1. P0 · 终端体验止血（强烈建议优先立项）

- [ ] **修复 `attachSocket` 双重 `MakeRaw` 导致的退出终端损坏**：[daemon_linux.go](../internal/mux/daemon_linux.go) 先调 `term.MakeRaw(fd)` 后又在 `enterTerminal()` 内再次调用并覆盖 `oldState`，导致退出/detach 后外层终端停留在 raw mode → 需单切片修复并加真 PTY `termios` 回归测试。
- [ ] **消除界面过时 `^G` 提示，统一动态显示 `prefixName`**：[tui_linux.go](../internal/mux/tui_linux.go)、[remote_status_linux.go](../internal/mux/remote_status_linux.go)、[brain_sync_linux.go](../internal/mux/brain_sync_linux.go) 硬编码 `^G`，实际生效前缀键为 `Ctrl+B`/`Ctrl+A` → 统一由 `a.prefixName` 渲染并加断言测试。
- [ ] **修复鼠标劫持、复制失效、粘包乱码与隐形底行热区**：[tui_linux.go](../internal/mux/tui_linux.go) 与 [mouse.go](../internal/mux/mouse.go) 需改为流式 SGR 拆包、AltScreen 滚轮透传、移除未渲染的底行点击热区、默认不破坏原生拖选复制（或提供完整复制模式 + OSC 52）。
- [ ] **修复 `statusMsg` 被鼠标 release 立即清空 & Daemon 下 `runEditor` 阻塞**：`handleInput` 对鼠标 release 不清空提示；Daemon 模式下按 `E` 编辑待收记忆改走前台接管帧而非在后台进程对 `/dev/null` 启动 `vi`。

## 2. P1 · 端到端闭环与架构边界债

- [ ] **升级 `bean-worker daemon` 为真正的自动抢单执行器**：[cmd/bean-worker/main.go](../cmd/bean-worker/main.go) `runDaemon` 当前只循环调用 `ListEligibleRuns` 打印，需接入 `claim` → `run-pty`/`run-once` + Outbox 补交循环。
- [ ] **补齐 6 类决策 Inbox 自动触发与前端接线**：在 [workflow_plan.go](../internal/store/postgres/workflow_plan.go)（`approval_required`）、[workflow_loss.go](../internal/store/postgres/workflow_loss.go)（失联 `run_failed`）与 [workflow_review_completion.go](../internal/store/postgres/workflow_review_completion.go)（审查通过转 `awaiting_accept`）同事务写入 `inbox_items`，并将控制面 `/v2/projects/{project_id}/inbox` 接入前端，与本地 Brain 待收记忆区隔。
- [ ] **拆分 2,938 行 `tui_linux.go` 并升级 VT / 渲染链路**：按 Owner 拍板的交互形态（纯终端 vs 终端+轻 Web），拆解渲染/输入/抽屉/工作流模块；纯终端路线需替换手写 SGR 拼接与全屏无 diff 重绘（加单元格级 diff + 16ms 帧合并 + `\x1b[?2026h` 同步输出）。
- [ ] **收口 `bean-server` 残留客户端子命令并加依赖门禁**：评估剥离 [cmd/bean-server/main.go](../cmd/bean-server/main.go) 中的 `mux`/`qbase`/`worker`/`init`/`projects` 等子命令，在 CI 新增依赖守卫脚本（强制 `cmd/bean`、`cmd/bean-worker` 零 `pgx/v5`，收口后禁止 `cmd/bean-server` 引入 `internal/mux`）。

## 3. P1/P2 · 文档漂移与仓库卫生

- [ ] **重写 [README.md](../README.md) 与修复 [scripts/try-coding.sh](../scripts/try-coding.sh)**：移除已不存在的 `bean desk`/`bean open`/`TestTwoFixturePrograms` 及 `bean serve` 旧命令，改为基于三角色二进制的可复跑上手路径。
- [ ] **升级 [ci/check_docs.py](../ci/check_docs.py) 增加命令与测试名防漂移检查**：除相对链接和 JSON 校验外，校验非历史文档中的 `-run '^Test...$'` 与顶层 `bean` 子命令在源码中真实存在。
- [ ] **补全 [.gitattributes](../.gitattributes) LF 规则并清理陈旧远端分支**：将 `*.md`、`*.py`、`*.yml`、`Dockerfile` 等纳入 `text eol=lf` 根治 WSL CRLF 噪音；清理已合入的远端历史分支，并在开发机按需执行 `git worktree prune`。
- [ ] **将旧 `docs/ba-*.md` 归档标态并与 `docs/spec/` 明确分层**：避免新人把 v1/单机过渡说明当成当前 CLI 契约。

## 4. 已转活跃计划（指针）

- [repo-kb-and-openspec](planning/repo-kb-and-openspec.md)：建立仓内 `.dev/` LLM Wiki 与 OpenSpec 文档治理骨架（当前闭环 `KB-01`）。

## 登记约定

新增轻量条目请写清「问题与源码证据 → 影响范围 → 触发条件 / 下一动作」；一旦进入多步实施或需独立验收，转为 `docs/planning/<kebab-slug>.md`，本页仅保留指针。
