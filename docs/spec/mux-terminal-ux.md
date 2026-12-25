# 终端编排与体验契约（`internal/mux`）

> 返回 Spec 索引：[README.md](README.md) ｜ 源码地图：[mux-render-and-input.md](../../.dev/tech/mux-render-and-input.md)

## 1. 目标交互合同（必须守住的底线）

1. **零损伤退出 / 分离**：无论正常退出、detach（`Ctrl+Q` / `<Prefix> q`）、信号中断还是 SSH 接管往返，客户端退出时必须 100% 恢复进入前的原始终端状态（退出 alt-screen、关闭鼠标追踪、恢复光标与 cooked `termios`）。
2. **键位与界面提示单一真相源**：界面顶栏、底栏与通知中显示的快捷键提示必须动态读取当前生效的 `prefixName`（默认 `Ctrl+B`，在 `$TMUX` 内自动避让为 `Ctrl+A`），严禁硬编码过时按键名。
3. **不破坏原生基础操作**：不能在未提供可用复制模式与剪贴板闭环前单方面封死原生鼠标拖选复制；AltScreen 下不得静默吞掉子进程滚轮；不得存在未渲染的隐形点击热区。
4. **分层状态感知与防抖**：状态判定优先采用协议级 Hook / `OSC 7501`，无 Hook 时降级 PTY 底部语义行匹配，无匹配诚实返回 `unknown`；仅对 `working -> idle` 做 3 次 / 700ms 单向防抖，`blocked` 零延迟上报；非焦点未读由视图层派生为 `done`。
5. **跨机接管零公网端口**：人工介入远端 `blocked` 任务时，客户端暂停 stdin 泵并恢复本地终端，直接通过固定参数 `ssh -t <host> bean-worker attach <session>`（无 shell 拼接）附着远端 Worker PTY，退出 SSH 后平滑重绘返回。
6. **不阻塞后台与不泄露凭据**：无客户端附着时守护进程持续排空 PTY 输出防子进程阻塞；子进程环境变量必须剥离全部 `BEAN_*_TOKEN` 与数据库连接串；Linux `Pdeathsig` 必须配合 `runtime.LockOSThread()` 绑定启动线程。

## 2. 当前平台边界

- `[源码核对]` `internal/mux` 交互会话、持久化 Daemon 与 `bean-worker attach` 当前仅支持 **Linux（含 WSL）**；非 Linux 平台由 [mux_other.go](../../internal/mux/mux_other.go) 返回明确不可用提示。是否扩展 macOS `unix` 实现待 Owner 在 [roadmap.md](../roadmap.md) 拍板。

## 3. 已知违反上述合同的现存缺陷（基线 `4edb66e5`）

以下缺陷均已通过源码逐行确认，属于最高优先级体验止血项（详情见 [2026-12-25 基线体检](../reviews/2026-12-25-repo-and-ux-baseline.md) 与 [backlog.md](../backlog.md)）：

- `daemon_linux.go` `attachSocket` 双重调用 `term.MakeRaw(fd)` 覆盖 `oldState`，导致退出/分离后破坏用户终端（违反合同 1）。
- 多处 UI 文案仍写死 `^G` 而非当前 `prefixName`（违反合同 2）。
- 强制开启 SGR 鼠标追踪但 `modeCopy` 为空壳、底行设隐形三段热区、AltScreen 吞滚轮、粘包鼠标转义码泄漏至子 PTY（违反合同 3）。
- `handleInput` 无条件清空 `statusMsg` 导致鼠标 release 擦除刚弹出的提示；Daemon 内调用 `runEditor` 阻塞 `/dev/null`。
- `vt.go` SGR 字符串拼接截断与无 Reflow / 无粘贴与键盘协议，叠加 `tui_linux.go`（2,938 行）全屏无 diff 重绘导致流式输出闪烁。
- `tui_linux.go` 默认绑定内存假后端 `NewMemoryDispatchBackend()`，已注册控制面项目反而关闭本地派工；右侧 `drawerInbox` 仅展示本地 Brain 待审记忆，未接入控制面 6 类决策 Inbox。
