# 从原讨论读取本地子进程回执

本功能只记录本地父进程直接观察到的事件。父进程不是 Agent；服务不会启动或控制进程，也不验证所报 PID 当前是否存在。未收到退出回执不代表进程在线。

- 父进程为每次启动分配一个新的 `native-` 加 64 位小写十六进制 ID。收到子进程的 ready 握手后，以 owner 身份 `PUT /v1/threads/ledger/native-sessions/{launch_id}`，提交 `{"kind":"ready","pid":123,"cli":"fixture"}`。`cli` 是 1–64 位 ASCII 标识，只允许字母、数字、下划线和连字符；不提交路径、命令、参数或密钥。
- 父进程等待该子进程结束并取得退出码后，对同一地址上报 `kind: "exit"`，保留原 PID、CLI，并附上整数 `exit_code`（0–255）。成功返回 `launch_id`、`cli`、`pid`、`ready_at`，退出后另有 `exited_at` 和 `exit_code`。时间由 PostgreSQL 记录。相同回执可重试，不改时间；迟到的匹配 ready 返回原退出回执。
- owner 或 main 用 `bean native-sessions` 读取 `GET /v1/threads/ledger/native-sessions`。结果是 `thread_id` 和 `sessions`，按 `ready_at`、`launch_id` 倒序，最多 50 条；窗口截断不删除记录。Worker 不可读写，main 不可写。
- 非法输入返回 400；权限不足返回 403；先报 exit 返回 404；已绑定的 PID、CLI 或退出码发生冲突返回 409。拒绝不修改回执。

运行 `sh scripts/test-postgres.sh go test -v ./cmd/bean -run '^TestNativeSessionReceipts$'`。测试使用独立 PostgreSQL schema、仓库生成的测试凭据和固定 `/bin/sh` 子程序；验证握手、真实 PID 和退出码、并发重放、拒绝、服务重启和读取窗口。功能不涉及心跳、SSH、远端 Worker、命令合成或模型动作。
