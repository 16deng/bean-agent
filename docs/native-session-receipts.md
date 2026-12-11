# 从原讨论读取本地子进程回执

本功能只记录本地父进程直接观察到的事件。父进程不是 Agent；服务不启动或控制进程，也不验证 PID 当前是否存在。未收到退出回执不代表进程在线。

- 父进程为每次启动分配 `native-` 加 64 位小写十六进制 ID。收到 ready 握手后，以 owner 身份向 `PUT /v1/threads/ledger/native-sessions/{launch_id}` 提交 `{"kind":"ready","pid":123,"cli":"fixture"}`。`cli` 为 1–64 位 ASCII 字母、数字、下划线或连字符；不提交路径、命令、参数或密钥。
- 等该子进程退出后，向同一地址提交 `kind: "exit"`，保留 PID 和 CLI，并附整数 `exit_code`（0–255）。回执含 `launch_id`、`cli`、`pid`、`ready_at`；退出后另有 `exited_at` 和 `exit_code`。时间由 PostgreSQL 记录；重试不改时间，迟到的匹配 ready 返回原退出回执。
- owner 或 main 用 `bean native-sessions` 读取 `GET /v1/threads/ledger/native-sessions`，返回 `thread_id` 和 `sessions`，按 `ready_at`、`launch_id` 倒序取最近 50 条。超出窗口的回执不会删除；用 `bean native-sessions LAUNCH_ID` 请求 `GET /v1/threads/ledger/native-sessions/{launch_id}`，按完整 ID 读取原讨论中的单条回执。Worker 不可读写，main 不可写。
- 非法输入返回 400，权限不足返回 403，查无该 ID 或先报 exit 返回 404，PID、CLI 或退出码冲突返回 409。拒绝不修改回执。

## 显式启动本地前台程序

在 Linux 或 macOS 的前台终端中，使用现有 owner `BEAN_TOKEN` 调用：

```sh
bean native-run --cli LABEL -- /absolute/program [args...]
```

启动前，父进程通过现有 loopback 控制服务请求 `GET /v1/threads/ledger/native-sessions/observation-authority`。该只读端点只向 owner 返回 `{"allowed":true}`；未确认权限时不启动。它不检查数据库写入是否可用。

程序按原样接收参数、当前目录和标准输入输出，不经 shell 或 PATH 搜索。子进程环境不传递 Bean 凭据，只包含有限的终端及区域设置、固定 PATH 和握手描述符设置。需要声明 ready 的程序可在保留 fd 3 的情况下调用 `bean native-handshake`，无需 token。助手只向配置的只写 FIFO 写入 `aw.native/1` 和一个 LF；stdout、无 LF 的片段、无效行和重复握手不会产生额外回执。未握手则不提交任何观察。

父进程在观察到握手后尝试提交一次 ready，并在直接子进程退出后尝试提交一次 exit。子进程退出后的管道读取有时限，后代保留写端不会无限阻塞父进程。API 或回执失败只告警，不改变子进程退出状态，不重启子进程，也不离线补交。终端中断由前台进程组接收；子进程若因信号退出，返回 `128 + 信号编号`。

用下列命令在临时 PostgreSQL 中复跑。真实控制终端用例验证固定子程序的输入、两次握手、正常退出、立即退出和 Ctrl-C。回执用例覆盖拒绝路径、控制端重启和超过列表窗口后的精确查找。

```sh
sh scripts/test-postgres.sh go test -race -count=1 -v -run '^Test(NativeSessionReceipts|NativeLaunchPTY)$' ./cmd/bean
```
