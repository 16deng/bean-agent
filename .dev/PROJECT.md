# BeanAgent 项目全景（PROJECT）

> 返回总入口：[Index.md](Index.md) ｜ 架构总纲：[docs/architecture-v3.md](../docs/architecture-v3.md) ｜ 路线图：[docs/roadmap.md](../docs/roadmap.md)

## 1. 一句话定位与源码基线

BeanAgent 是面向个人开发者的 **Terminal-First 多机异步 Agent 编排工作台**（Go 1.25 + PostgreSQL 17）。

- **源码基线**：`master` @ `4edb66e5`（PR #247 `pr9/stage3-inbox`）。
- **核心依赖**：[go.mod](../go.mod) 保持极简第三方依赖（`pgx/v5`、`chzyer/readline`、`rivo/uniseg`、`golang.org/x/{term,sys,text,sync}`）。
- **代码体量（`master` @ `4edb66e5` 实测）**：441 个 Go 文件（含 176 个测试文件），非测试代码 35,234 行、测试代码 30,609 行。

## 2. 三角色二进制与依赖铁律

| 二进制 | 入口文件 | 核心职责 | 数据库依赖红线 | 平台现状（源码核对） |
| :--- | :--- | :--- | :--- | :--- |
| `bean` | [cmd/bean/main.go](../cmd/bean/main.go) | 轻客户端：默认进入 `mux` 终端、`login` / `doctor`（`~/.bean/profile.json`）、`qbase`、`brain sync`、`ctl` | **严格零 `pgx/v5` 依赖**（已通过 `go list -deps ./cmd/bean` 验证） | `mux` 交互强绑定 Linux（[mux_other.go](../internal/mux/mux_other.go) 在非 Linux 返回不可用） |
| `bean-server` | [cmd/bean-server/main.go](../cmd/bean-server/main.go) | 常驻控制面：独占 PostgreSQL、托管 `v2` 工作流 HTTP API、失联巡检、`mcp` 桥接 | 独占 `pgx/v5` 连接，默认仅监听 loopback（`127.0.0.1:8389`） | Linux / macOS 可运行；Docker 栈见 [Dockerfile](../Dockerfile) 与 [docker-compose.yml](../docker-compose.yml) |
| `bean-worker` | [cmd/bean-worker/main.go](../cmd/bean-worker/main.go) | 跨机执行器：`pair`、`run-once`、`run-pty`、`attach`、`eligible-runs`、`daemon` | **严格零 `pgx/v5` 依赖**（已通过 `go list -deps ./cmd/bean-worker` 验证） | `run-pty` / `attach` 依赖 Linux PTY 与 Unix Socket；`daemon` 目前仅轮询列表，尚未自动 `claim` 执行 |

> 已知角色边界残留：`cmd/bean-server/main.go` 当前仍保留 `mux` / `qbase` / `worker` / `init` / `projects` / `work-note` / `devices` 等客户端/执行器子命令并引入 `internal/mux`，后续收口见 [backlog.md](../docs/backlog.md)。

## 3. 内部包地图（17 个 `internal/...` Go 包）

| 分层 | 包路径 | 源码 / 测试文件数 | 职责边界 |
| :--- | :--- | :--- | :--- |
| 领域模型 | `internal/domain` | 50 / 11 | 全仓共享强类型、摘要规范化、路径校验、错误码 `Fault`、Inbox/Brain/Workflow 契约 |
| 控制面 API | `internal/control` | 21 / 1 | HTTP 路由、角色鉴权（`owner`/`main`/`worker`/`Device`）、严格 JSON 解码（`DisallowUnknownFields`） |
| 持久层 | `internal/store/postgres` | 35 / 28 | PostgreSQL 11 份嵌入式 SQL 迁移、摘要防篡改、全局偏序锁与强事务状态机 |
| 终端编排 | `internal/mux` | 25 / 27 | 自研 VT 仿真、双栏 TUI、分层状态探测、Daemon 帧协议、Headless PTY 附着与 SSH 接管 |
| 记忆与知识 | `internal/brain` | 7 / 3 | 项目隔离记忆卡（≤15 张 / ≤1536B）、后台提炼、待审队列、`If-Match` 乐观锁中央同步 |
| 外部知识库 | `internal/qbase` | 7 / 4 | 外部 Markdown Vault 的 POSIX 安全读取（`openat` + `O_NOFOLLOW` + 硬链接校验）与独占导出 |
| Worker 引擎 | `internal/workerengine` | 13 / 8 | 单次执行、Headless PTY 执行、心跳竞态保护、任务上下文预取、HTTP 写回重试、单槽 WarmPool |
| Worker CLI | `internal/workercli` | 1 / 1 | `bean-worker` 与旧入口复用的 `pair` / `eligible-runs` / `attach` 命令实现 |
| 断线补交 | `internal/outbox` | 3 / 4 | 本地目录锁、临时文件非覆盖原子改名、`sha256` 墓碑防重跑 |
| 工作区隔离 | `internal/workspace` | 18 / 7 | Git worktree 隔离与 GC、目录写锁、无网络沙箱检查、补丁校验与组合检查 |
| 宿主项目 | `internal/project` | 13 / 8 | 项目注册绑定、受控文件操作、安全补丁落盘（并发手改冲突自动切分支）、交付导出 |
| 客户端 SDK | `internal/client` | 37 / 27 | 控制面 HTTP 客户端（`Client` 与 `DeviceClient`） |
| 本地配置 | `internal/profile` | 2 / 2 | `~/.bean/profile.json`（`0600`）加载/保存、`prefix_key` 避让与 `bean doctor` 探测 |
| MCP 桥 | `internal/mcp` | 5 / 0 | stdio JSON-RPC 2.0 本地 MCP Server（仅检索/起草/核对/派工，严禁审批与签收） |
| 外部适配器 | `internal/adapter/codex` | 6 / 3 | Codex AppServer / 沙箱金丝雀探活与首字节埋点 |
| 辅助领域 | `internal/coding` · `internal/inputbundle` | 4 / 3 | 编程合同与输入打包辅助 |

## 4. 常用构建与验证命令

```sh
# 1. 编译三角色二进制
go build ./cmd/bean ./cmd/bean-server ./cmd/bean-worker

# 2. 静态检查与无 PostgreSQL 单元测试
go vet ./...
go test -count=1 ./internal/domain ./internal/brain ./internal/profile ./internal/outbox ./internal/mux/...

# 3. 验证三角色数据库依赖红线（期望均无输出）
go list -deps ./cmd/bean | grep pgx
go list -deps ./cmd/bean-worker | grep pgx

# 4. 完整 PostgreSQL 回归（需本地 PostgreSQL 服务端工具，非 root 运行）
bash ci/check_go.sh --postgres

# 5. 文档链接与 fenced JSON 示例检查（需安装 ci/requirements.txt）
python3 ci/check_docs.py
```

> 详细 CI 流程见 [ci/README.md](../ci/README.md) 与 [.github/workflows/ci.yml](../.github/workflows/ci.yml)。注意：当前 [README.md](../README.md) 与 [scripts/try-coding.sh](../scripts/try-coding.sh) 仍包含三角色拆分前的旧命令，修正事项已登记在 [backlog.md](../docs/backlog.md)。
