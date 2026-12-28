# 模块依赖图与两步追代码指南

> 返回技术索引：[Index.md](Index.md) ｜ 返回总入口：[../Index.md](../Index.md)

## 1. 模块依赖全景图（源码核对）

```mermaid
flowchart TD
    Bean["cmd/bean\n(轻客户端 · 零 pgx)"]
    Worker["cmd/bean-worker\n(跨机执行器 · 零 pgx)"]
    Server["cmd/bean-server\n(常驻控制面 · 独占 pgx)"]

    Profile["internal/profile"]
    Mux["internal/mux\n(TUI / VT / Daemon / Headless PTY)"]
    Brain["internal/brain"]
    QBase["internal/qbase"]
    Client["internal/client"]
    WorkerCLI["internal/workercli"]
    WorkerEng["internal/workerengine"]
    Outbox["internal/outbox"]
    Workspace["internal/workspace"]
    Project["internal/project"]
    MCP["internal/mcp"]
    Control["internal/control"]
    PG["internal/store/postgres"]
    Domain["internal/domain"]

    Bean --> Profile
    Bean --> Mux
    Bean --> Brain
    Bean --> QBase
    Bean --> Client

    Worker --> WorkerCLI
    WorkerCLI --> WorkerEng
    WorkerCLI --> Client
    WorkerCLI --> Mux
    WorkerEng --> Client
    WorkerEng --> Outbox
    WorkerEng --> Workspace
    WorkerEng --> Mux
    WorkerEng --> Brain

    Server --> Control
    Server --> PG
    Server --> Project
    Server --> MCP
    Server -. "历史残留(待剥离)" .-> Mux

    Control --> PG
    Control --> Project
    Control --> Domain
    PG --> Domain
    Mux --> Brain
    Mux --> Client
    Mux --> Profile
    Mux --> Project
    Mux --> Workspace
    Brain --> QBase
    Brain --> Domain
    Client --> Domain
```

## 2. 两步追代码法

接手任意变更或排查线上问题时，按以下两步定位，不盲扫全仓：

### 第一步：定位入口（Entry）

- **用户 CLI 命令**：先查 [cmd/bean/main.go](../../cmd/bean/main.go)、[cmd/bean-server/main.go](../../cmd/bean-server/main.go) 或 [cmd/bean-worker/main.go](../../cmd/bean-worker/main.go) 的 `switch args[0]`。
- **控制面 HTTP 接口**：先查 [internal/control/http.go](../../internal/control/http.go) 的 `NewWithWorkflowAdmission`，再跳对应子注册函数（`registerProjects` / `registerWorkflowPlans` / `registerWorkflowRuns` / `registerWorkflowSessions` / `registerWorkflowNotes` / `registerBrain` / `registerInbox`）。
- **TUI 按键 / 鼠标 / 渲染**：先查 [internal/mux/tui_linux.go](../../internal/mux/tui_linux.go) 的 `handleInput` → `handlePrefixInputLocked` / `handleFocusInputLocked` / `handleMouseLocked` 与 `renderFrame`。
- **MCP 工具调用**：先查 [internal/mcp/server.go](../../internal/mcp/server.go) 的 `dispatch` → `callTool`。

### 第二步：追踪数据流（Data Flow）

按固定分层向下追，核对每一层的校验与失败返回码：

1. **协议入口层**：`cmd/*` 或 `internal/control/*`（鉴权、路径参数解析、`limitedInput` + `DisallowUnknownFields`）。
2. **领域校验层**：`internal/domain/*`（不变量、摘要 SHA-256、错误 `Fault` 映射为 400/401/403/404/409/501）。
3. **持久化 / 执行层**：`internal/store/postgres/*`（事务隔离级别、偏序锁、SQL `CHECK` 与唯一索引）或 `internal/workerengine/*` + `internal/outbox/*` + `internal/workspace/*`。
4. **回执与副作用层**：是否同事务写入 `inbox_items`、是否写本地 Outbox 墓碑、是否触发 `triggerRedraw()`。

## 3. 三条高频主链路追踪样例

### 链路 A：一次 V2 幂等派工（Owner/Main → Server → PostgreSQL）

1. 客户端（`bean ctl` / `internal/mcp/workflow_dispatch.go` / `internal/client`）发 `PUT /v2/projects/{project_id}/plans/{revision}/issues/{issue_key}/run-requests/{key}`。
2. [internal/control/workflow_run.go](../../internal/control/workflow_run.go) 经 `h.auth` 鉴权（拒绝 `worker` 令牌）并严格解码输入。
3. [internal/store/postgres/workflow_run.go](../../internal/store/postgres/workflow_run.go) 开启 `ReadCommitted` 事务：依次按偏序锁 `bean_projects FOR UPDATE` → `bean_v2_issues FOR UPDATE` → 对上游已签收交付加 `FOR SHARE` 冻结 `upstream_deliveries_json`，按 `(issue_id, idempotency_key)` 做幂等重放或建 `queued` Run。
4. 同一键、同负载重发返回原回执（HTTP 200）；同键不同负载返回 `domain.KeyConflict`（HTTP 409）。

### 链路 B：Worker 单次执行、心跳与断线补交

1. [cmd/bean-worker/main.go](../../cmd/bean-worker/main.go) 进入 `run-once` 或 `run-pty`，委托 [cmd/bean-worker/worker_once.go](../../cmd/bean-worker/worker_once.go) 经 [internal/workercli/workercli.go](../../internal/workercli/workercli.go) 调用 `internal/workerengine`。
2. `internal/workerengine/once.go` 经 `DeviceClient` 依次执行 `claim` → `start` → 读取输入清单与上游补丁 → 调用 [prefetch.go](../../internal/workerengine/prefetch.go) 组装轻量任务简报。
3. 执行期包在 [heartbeat.go](../../internal/workerengine/heartbeat.go) 的 `RunExecuteWithHeartbeat` 内（开工前先同步打一次心跳，后台每 30s 续约，明确拒绝通过 `context.WithCancelCause` 覆盖任务结果）。若走 `run-pty`，由 [pty_linux.go](../../internal/workerengine/pty_linux.go) 托管 Headless PTY 并附带状态上报与 Unix Socket 接管。
4. 沙箱检查通过后，[internal/outbox/workflow.go](../../internal/outbox/workflow.go) 先原子落盘 `sha256` 与 `completion.json`，再经 [writeback.go](../../internal/workerengine/writeback.go) HTTP 写回控制面；控制面确认回执摘要匹配后只删除 `completion.json`，保留 `sha256` 墓碑防重跑。

### 链路 C：用户运行 `bean` 进入持久化终端

1. [cmd/bean/main.go](../../cmd/bean/main.go) 无参数调用 `runMux(nil)` → [internal/mux/tui_linux.go](../../internal/mux/tui_linux.go) `CommandWithControl`。
2. 默认非 `--foreground` 模式调用 [default_linux.go](../../internal/mux/default_linux.go) `runDefaultAttached`：查询 Unix Socket 对应守护进程，不存在则 `os.Executable()` 派生 `bean mux daemon`（`Setsid: true`，日志落盘至 `<daemon-dir>/<name>.log`）。
3. 客户端调 [daemon_linux.go](../../internal/mux/daemon_linux.go) `AttachDaemon` → `attachSocket`：发送 `frameHello`（含窗口行列），通过 [input_pump_linux.go](../../internal/mux/input_pump_linux.go) 转发键盘/鼠标帧，接收服务端推送的 `frameRender` 全屏帧与 `frameSSH` 接管请求。
