# 从原讨论读取本地子进程回执

本功能只记录本地父进程直接观察到的事件。父进程不是 Agent；服务不启动或控制进程，也不验证 PID 当前是否存在。未收到退出回执不代表进程在线。

- 父进程为每次启动分配 `native-` 加 64 位小写十六进制 ID。收到 ready 握手后，以 owner 身份向 `PUT /v1/threads/ledger/native-sessions/{launch_id}` 提交 `{"kind":"ready","pid":123,"cli":"fixture"}`。`cli` 为 1–64 位 ASCII 字母、数字、下划线或连字符；不提交路径、命令、参数或密钥。
- 等该子进程退出后，向同一地址提交 `kind: "exit"`，保留 PID 和 CLI，并附整数 `exit_code`（0–255）。回执含 `launch_id`、`cli`、`pid`、`ready_at`；退出后另有 `exited_at` 和 `exit_code`。时间由 PostgreSQL 记录；重试不改时间，迟到的匹配 ready 返回原退出回执。
- owner 或 main 用 `bean native-sessions` 读取 `GET /v1/threads/ledger/native-sessions`，返回 `thread_id` 和 `sessions`，按 `ready_at`、`launch_id` 倒序取最近 50 条。超出窗口的回执不会删除；用 `bean native-sessions LAUNCH_ID` 请求 `GET /v1/threads/ledger/native-sessions/{launch_id}`，按完整 ID 读取原讨论中的单条回执。Worker 不可读写，main 不可写。
- 非法输入返回 400，权限不足返回 403，查无该 ID 或先报 exit 返回 404，PID、CLI 或退出码冲突返回 409。拒绝不修改回执。

验证命令：`sh scripts/test-postgres.sh go test -v ./cmd/bean -run '^TestNativeSessionReceipts$'`。测试使用独立 PostgreSQL schema 和固定 `/bin/sh` 子程序，覆盖真实退出、回执重放、服务重启、列表窗口及按旧 ID 精确读取。本次变更未独立运行验证。

<!-- 合入锚点：internal/control/http.go 中紧接使用 h.auth(200, h.nativeSessions) 的列表 GET 注册，按相同方式注册 GET /v1/threads/ledger/native-sessions/{launch_id}，使用 h.auth(200, h.nativeSession)。cmd/bean/main.go 中修改 case "native-sessions":：零参数保留原列表 request()；一个参数先用 domain.ValidNativeLaunchID 校验，再把 "/" 加完整 ID 拼到原 GET 路径并沿用 request()；非法 ID 或多余参数返回 domain.Invalid。命令用法改为 native-sessions [LAUNCH_ID]。 -->
