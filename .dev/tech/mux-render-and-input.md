# 终端编排与 TUI 地图（`internal/mux`）

> 返回技术索引：[Index.md](Index.md) ｜ 现行体验契约：[mux-terminal-ux.md](../../docs/spec/mux-terminal-ux.md)

`internal/mux` 是全仓最大包（8,954 行源码 + 4,897 行测试），当前**强绑定 Linux**（非 Linux 由 [mux_other.go](../../internal/mux/mux_other.go) 返回不可用错误，仅保留 `DiscoverCLIs` 与 `skill`）。

## 1. 核心文件职责分布

| 文件 | 行数 | 职责 |
| :--- | :--- | :--- |
| [tui_linux.go](../../internal/mux/tui_linux.go) | 2,938 | 上帝文件：CLI 解析、四态输入状态机、鼠标分派、3 个右侧抽屉（Brain / 本地 Pending / Reviewer）、工作流确认/评论/Diff 预览、全屏 ANSI 渲染 |
| [vt.go](../../internal/mux/vt.go) | 1,026 | 纯 Go 简易 VT100 缓冲（主/备屏、2000 行 scrollback 批压缩、OSC 7501 解析、`ContentSeq` 变更序号） |
| [daemon_linux.go](../../internal/mux/daemon_linux.go) | 850 | 持久化后台守护进程（`SO_PEERCRED` UID 校验）、单活客户端交接、`attachSocket` 客户端循环与 `frameSSH` 接管 |
| [harness.go](../../internal/mux/harness.go) | 424 | 内置 Agent CLI 注册表（`claude`、`codex` 等）与 `SystemPromptFlag` 注入 |
| [bridge_linux.go](../../internal/mux/bridge_linux.go) | 400 | 本地内存派工 Unix Socket 桥（供子会话回传 `dispatch` / `comment`） |
| [session_linux.go](../../internal/mux/session_linux.go) | 342 | Linux PTY 创建（`TIOCSPTLCK` + `TIOCGPTPEER`）、`runtime.LockOSThread()` 绑定 `Pdeathsig`、凭据环境变量剥离 |
| [headless_attach_linux.go](../../internal/mux/headless_attach_linux.go) | 289 | Worker 端 Headless PTY 附着宿主（socket 位于 `~/.bean/run/w-<session>.sock`，路径上限 100 字节） |
| [detect.go](../../internal/mux/detect.go) | 286 | 分层状态识别（Hook / OSC 7501 优先 → 底部语义行兜底 → `unknown`），`working -> idle` 3 次/700ms 单向防抖，`blocked` 零延迟 |
| [remote_status_linux.go](../../internal/mux/remote_status_linux.go) | 156 | 按 `~/.bean/profile.json` 每秒轮询控制面 `ListWorkflowRunStatuses`，新 `blocked` 响铃提示 SSH 接管 |
| [default_linux.go](../../internal/mux/default_linux.go) | 131 | `bean` 无参默认自动拉起并附着持久化守护进程 |
| [input_pump_linux.go](../../internal/mux/input_pump_linux.go) | 103 | 可暂停的 `unix.Poll` 输入泵（SSH 接管时让出 stdin 所有权） |
| [mouse.go](../../internal/mux/mouse.go) | 64 | SGR 鼠标转义序列解析（`ESC [ < b ; col ; row M/m`） |

## 2. 关键底层不变量

- **`Pdeathsig` + `LockOSThread`**：[session_linux.go](../../internal/mux/session_linux.go) 启动子进程时必须在独立 goroutine 中调用 `runtime.LockOSThread()` 并持续到 `cmd.Wait()` 结束，因为 Linux `PR_SET_PDEATHSIG` 绑定的是启动线程（M）而非进程。
- **Detach 不断流**：[daemon_linux.go](../../internal/mux/daemon_linux.go) 无客户端附着时仍由 `Session.runLoop()` 持续读取 PTY master 排空缓冲区，防止子进程写满内核管道死锁。
- **凭据隔离**：`sessionEnv()` 显式剥离 `BEAN_TOKEN`、`BEAN_OWNER_TOKEN`、`BEAN_MAIN_TOKEN`、`BEAN_WORKER_TOKEN`、`BEAN_DEVICE_TICKET`、`BEAN_DATABASE_URL` 等敏感变量。

## 3. 已源码核实的体验坑位（P0 / P1 清单）

以下缺陷均已在基线 `4edb66e5` 逐行复核，修复跟踪见 [docs/backlog.md](../../docs/backlog.md) 与 [2026-12-25 基线体检](../../docs/reviews/2026-12-25-repo-and-ux-baseline.md)：

1. **【P0 · 退出损坏终端】双重 `MakeRaw` 覆盖 `oldState`**：[daemon_linux.go](../../internal/mux/daemon_linux.go) `attachSocket` 先调一次 `oldState, err := term.MakeRaw(fd)`，随后立刻调 `enterTerminal()` 再次 `term.MakeRaw(fd)` 并覆写 `oldState`，导致退出/分离时把用户外层终端恢复成了 raw mode。
2. **【P0 · 假快捷键提示】文案写 `^G`，代码认 `Ctrl+B` / `Ctrl+A`**：[tui_linux.go](../../internal/mux/tui_linux.go)、[remote_status_linux.go](../../internal/mux/remote_status_linux.go) 与 [brain_sync_linux.go](../../internal/mux/brain_sync_linux.go) 多处硬编码提示 `^G`，但 `effectivePrefixKey()` 默认返回 `0x02`（`Ctrl+B`，`$TMUX` 下避让为 `Ctrl+A`）。
3. **【P0 · 鼠标劫持与复制失效】**：默认开启 `\x1b[?1000h\x1b[?1006h` 破坏原生拖选复制，但 `modeCopy` 仅为空壳；最底行被划为三段隐形点击热区却无常驻按钮；AltScreen 下鼠标滚轮被直接吞掉；`parseSGRMouse` 要求整包恰好是一条事件，配合 256 字节读缓冲，粘包时会向子 PTY 泄漏转义乱码。
4. **【P0 · 状态提示闪失 & Daemon 卡死】**：`handleInput` 入口无条件清空 `a.statusMsg`（鼠标松开即清掉刚显示的提示）；Inbox 抽屉按 `E` 调用 `runEditor` 在后台 Daemon 内直接运行 `vi` 绑定 `/dev/null` 并持锁阻塞。
5. **【P1 · 终端仿真薄弱与全屏闪烁】**：[vt.go](../../internal/mux/vt.go) `applySGR` 采用字符串拼接超 128 字节粗暴清空、缺少 Bracketed Paste / Kitty 键盘协议 / 设备查询 / Reflow，且 `putRune` 丢弃组合字符；渲染层无单元格级 diff、无帧合并、无 `\x1b[?2026h` 同步输出保护。
6. **【P1 · 前后端割裂】**：`tui_linux.go` 默认绑定内存假后端 `NewMemoryDispatchBackend()`，已注册控制面项目反而关闭本地派工；右侧 `drawerInbox` 展示的是本地 Brain 待审记忆，尚未接入控制面 `/v2/projects/{project_id}/inbox` 6 类决策 Inbox。
