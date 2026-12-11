# 从原讨论读取本地子进程回执

本功能只记录本地父进程直接观察到的事件。父进程不是 Agent；服务不启动或控制进程，也不验证 PID 当前是否存在。未收到退出回执不代表进程在线。

- 父进程为每次启动分配 `native-` 加 64 位小写十六进制 ID。收到 ready 握手后，以 owner 身份向 `PUT /v1/threads/ledger/native-sessions/{launch_id}` 提交 `{"kind":"ready","pid":123,"cli":"fixture"}`。`cli` 为 1–64 位 ASCII 字母、数字、下划线或连字符；不提交路径、命令、参数或密钥。
- 等该子进程退出后，向同一地址提交 `kind: "exit"`，保留 PID 和 CLI，并附整数 `exit_code`（0–255）。回执含 `launch_id`、`cli`、`pid`、`ready_at`；退出后另有 `exited_at` 和 `exit_code`。时间由 PostgreSQL 记录；重试不改时间，迟到的匹配 ready 返回原退出回执。
- owner 或 main 用 `bean native-sessions` 读取 `GET /v1/threads/ledger/native-sessions`，返回 `thread_id` 和 `sessions`，按 `ready_at`、`launch_id` 倒序取最近 50 条。超出窗口的回执不会删除；用 `bean native-sessions LAUNCH_ID` 请求 `GET /v1/threads/ledger/native-sessions/{launch_id}`，按完整 ID 读取原讨论中的单条回执。Worker 不可读写，main 不可写。
- 非法输入返回 400，权限不足返回 403，查无该 ID 或先报 exit 返回 404，PID、CLI 或退出码冲突返回 409。拒绝不修改回执。

用下列命令在临时 PostgreSQL 中复跑。用例让固定子程序发出握手并退出，核对重复上报、错误回执、控制端重启和超过列表窗口后的精确查找。

```sh
sh scripts/test-postgres.sh go test -race -count=1 -v -run '^TestNativeSessionReceipts$' ./cmd/bean
```
