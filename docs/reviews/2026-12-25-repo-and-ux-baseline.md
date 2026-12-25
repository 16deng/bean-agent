# 2026-12-25 · BeanAgent 仓库架构与终端体验基线体检（冻结记录）

> 返回评审索引：[README.md](README.md) ｜ 后续行动去向：[../backlog.md](../backlog.md) · [../planning/README.md](../planning/README.md)
> 核查基线：`master` @ `4edb66e582aa6fcc0c58c5bf432ea8fab32e2eb9`（PR #247 `pr9/stage3-inbox`）
> 口径说明：本记录全部结论均经源码逐行核对与只读命令实测确认，未包含未合入分支 `pr10/stage3-steers`。

## 1. 总体结论

BeanAgent 后端工程底座（PG 强约束、全局偏序锁、SHA-256 方案冻结、心跳竞态回收、Outbox 原子落盘与墓碑、Central Brain 乐观锁同步）已达到高工程水准；但用户直接面对的前台入口 `internal/mux`、端到端接线以及文档治理存在显著短板，表现为“**后端强、前台破、文档旧**”。

## 2. 源码核对发现清单

### A. 终端交互 P0 硬伤（`internal/mux`）

| 编号 | 位置 | 现象与根因 | 严重度 | 行动去向 |
| :--- | :--- | :--- | :--- | :--- |
| UX-01 | [daemon_linux.go](../../internal/mux/daemon_linux.go) `attachSocket` | 先调用 `oldState, err := term.MakeRaw(fd)`，随即在 `enterTerminal()` 内再次调用 `term.MakeRaw(fd)` 并覆写 `oldState`，导致退出/分离时把用户外层终端恢复为 raw mode | **阻断（P0）** | [backlog.md](../backlog.md) |
| UX-02 | [tui_linux.go](../../internal/mux/tui_linux.go) · [remote_status_linux.go](../../internal/mux/remote_status_linux.go) · [brain_sync_linux.go](../../internal/mux/brain_sync_linux.go) | 顶栏、底栏与通知硬编码 `^G`，实际前缀键已改为 `Ctrl+B`（`$TMUX` 下 `Ctrl+A`） | **阻断（P0）** | [backlog.md](../backlog.md) |
| UX-03 | [tui_linux.go](../../internal/mux/tui_linux.go) · [mouse.go](../../internal/mux/mouse.go) · [input_pump_linux.go](../../internal/mux/input_pump_linux.go) | 默认开启 SGR 鼠标追踪废掉原生复制而 `modeCopy` 为空壳；最底行有未渲染的三段隐形热区；AltScreen 吞滚轮；256B 缓冲 + 整包 `parseSGRMouse` 在粘包时泄漏转义乱码 | **高（P0）** | [backlog.md](../backlog.md) |
| UX-04 | [tui_linux.go](../../internal/mux/tui_linux.go) `handleInput` & `runEditor` | `handleInput` 入口无条件清空 `a.statusMsg`（鼠标松开即抹除提示）；Daemon 模式下按 `E` 编辑待收记忆直接在后台向 `/dev/null` 启动 `vi` 并持锁阻塞 | **高（P0）** | [backlog.md](../backlog.md) |
| UX-05 | [vt.go](../../internal/mux/vt.go) · [tui_linux.go](../../internal/mux/tui_linux.go) | `applySGR` 字符串拼接超 128 字节粗暴重置、缺 Bracketed Paste / Kitty 键盘协议 / Reflow、丢弃零宽组合字符；2,938 行单文件全屏无 diff 重绘导致流式输出闪烁 | **高（P1）** | [backlog.md](../backlog.md) |

### B. 端到端未闭环与角色残留

| 编号 | 位置 | 源码核实缺口 | 行动去向 |
| :--- | :--- | :--- | :--- |
| E2E-01 | [cmd/bean-worker/main.go](../../cmd/bean-worker/main.go) `runDaemon` | 仅循环调用 `ListEligibleRuns` 打印，尚未自动 `claim` 并拉起 `run-pty`/`run-once` | [backlog.md](../backlog.md) |
| E2E-02 | [workflow_plan.go](../../internal/store/postgres/workflow_plan.go) · [workflow_loss.go](../../internal/store/postgres/workflow_loss.go) · [workflow_review_completion.go](../../internal/store/postgres/workflow_review_completion.go) · [tui_linux.go](../../internal/mux/tui_linux.go) | 决策 Inbox 缺少 `approval_required`、失联 `run_failed` 与独立审查通过转 `awaiting_accept` 同事务自动建单；TUI 默认绑定 `NewMemoryDispatchBackend()` 且已注册项目关闭本地派工，`drawerInbox` 仍仅读本地 Brain 待审队列，未接入控制面 `/v2/projects/{project_id}/inbox` | [backlog.md](../backlog.md) |
| E2E-03 | [cmd/bean-server/main.go](../../cmd/bean-server/main.go) | 仍保留 `mux`/`qbase`/`worker`/`init`/`projects`/`work-note`/`devices` 过渡子命令并依赖 `internal/mux` | [backlog.md](../backlog.md) |

### C. 文档漂移与工程治理债

| 编号 | 位置 | 源码核实缺口 | 行动去向 |
| :--- | :--- | :--- | :--- |
| DOC-01 | [README.md](../../README.md) · [scripts/try-coding.sh](../../scripts/try-coding.sh) | 仍引用三角色拆分前已移除的 `bean desk`/`bean open`/`bean serve` 与 `./cmd/bean` `TestTwoFixturePrograms` | [backlog.md](../backlog.md) |
| DOC-02 | [ci/check_docs.py](../../ci/check_docs.py) · [.github/workflows/ci.yml](../../.github/workflows/ci.yml) | 缺少 `pgx` 依赖边界守卫、文档命令/测试名存在性检查与真实 PTY 体验回归门禁 | [backlog.md](../backlog.md) |
| DOC-03 | [.gitattributes](../../.gitattributes) | 仅约束 `*.go`/`*.sql`/`*.sh`/`go.mod`/`go.sum` 为 LF，未覆盖 `*.md`/`*.py`/`*.yml`/`Dockerfile`，导致 WSL 挂载盘产生 24 文件 CRLF 噪音 | [backlog.md](../backlog.md) |

## 3. 已验证保持健康的底线

- `go list -deps ./cmd/bean` 与 `go list -deps ./cmd/bean-worker` 均确认**零 `pgx/v5` 依赖**。
- `architecture-v3.md` 规划清理的 10 项旧原型包与包装二进制（`internal/workbench`、`internal/terminal`、`internal/live`、`internal/fixture`、`internal/followlocal`、`examples/`、`cmd/bean-{antigravity-*,codebuddy-worker}`、`docs/references/`）均已移除。
