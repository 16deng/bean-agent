# 重接本地托管终端

在 Linux 上，绑定项目的 `bean serve` 可以托管一条真实终端。前端分离或退出后，服务继续持有同一个 PTY 和子进程。本入口只接收操作者明确输入的字符。

## 启动和重接

1. 保留已有 `bean serve` 配置，设置 `BEAN_PROJECT_ROOT`，再设置 `BEAN_TERMINAL_SOCKET` 和 `BEAN_TERMINAL_PROGRAM`。Socket 名用 `@` 加本机唯一的名字（如 `@bean-my-project`），程序填受信任的绝对可执行文件路径。服务以已绑定目录作为子进程工作目录，向程序传递和 `bean native-run` 相同的基础终端环境，不附加握手 FD。
2. 在本机用户的前台终端使用相同的 `BEAN_TERMINAL_SOCKET`，并通过 `BEAN_TOKEN` 选择该项目现有的 owner 凭据。执行 `bean terminal start`，控制台显示会话 ID 和 PID。程序只能由服务配置指定，CLI 不接受命令或参数。
3. 按 **Ctrl-]** 分离，也可以关闭前端。新终端用同一凭据执行 `bean terminal attach`。命令先查询当前会话，再通过该确切 ID 接回原进程。也可以用 `bean terminal attach SESSION_ID` 明确指定会话。尚无会话或查询后会话被替换时，命令会报告找不到会话。活动期间只允许一个输入端，另一端应等待已附着端分离。
4. 用 `bean terminal status [SESSION_ID]` 查询 PID、是否附着和退出码。`null` 表示还没有退出回执。原进程退出后，附着的 CLI 和随后对该会话执行的 `attach` 都报告并返回实际退出码。服务保留这一状态到下一次显式 `start`。

本地 Unix socket 核对两端的 Linux 用户和进程身份，并互证项目 owner 凭据。终端字节在通过校验后才传送，服务没有新增 TCP 监听。项目数据库仍需通过原有绑定检查。进程所有权限沿用服务的操作系统用户，选定程序应由信任该账户的 owner 管理。

分离期间服务继续读 PTY，避免子进程因输出堵塞。这个入口保留真实进程状态，分离期间的输出会被丢弃。终端尺寸在每次附着时设置。服务停止会清理直接子进程；服务重启不会恢复进程、旧会话 ID 或退出回执。

## 复跑

```sh
sh scripts/test-postgres.sh go test -race -v -count=1 -run '^TestManagedTerminalPTY$' ./cmd/bean
```

实测在 Linux 上启动固定程序，省略 ID 重接后仍使用同一 PID 和内存变量，可以继续收发并返回退出码。复跑也覆盖显式 ID、无会话、过期 ID、越权和附着冲突，以及终端属性恢复、服务停止后回收子进程和绑定目录替换时保全原文件。SSH、手机或 Mac 实机、真实模型、自主派工和 TUI 操作仍需独立验收。底层终端和本地互证使用 Linux 的 [PTY](https://man7.org/linux/man-pages/man7/pty.7.html) 和 [Unix socket](https://man7.org/linux/man-pages/man7/unix.7.html)。
