# 三角色架构与 CLI 契约

> 返回 Spec 索引：[README.md](README.md) ｜ 源码全景：[PROJECT.md](../../.dev/PROJECT.md)

## 1. 角色分工与依赖红线

BeanAgent 的运行时拆分为三个职责单一的 Go 二进制：

| 角色 | 包入口 | 唯一职责 | 强制依赖边界 |
| :--- | :--- | :--- | :--- |
| **`bean`** | [cmd/bean/main.go](../../cmd/bean/main.go) | 开发者日常交互轻客户端：持久化真终端、本地配置诊断、Brain 同步、可选 `qbase`、底层 `ctl` 调试 | **禁止依赖 `github.com/jackc/pgx/v5`** |
| **`bean-server`** | [cmd/bean-server/main.go](../../cmd/bean-server/main.go) | 常驻控制面与唯一事实源：独占 PostgreSQL、提供 `v2` 工作流 / Inbox / Brain HTTP API、失联巡检、本地 `mcp` 桥 | 独占 PostgreSQL 连接；`BEAN_ADDR` 强制为 loopback IP（默认 `127.0.0.1:8389`） |
| **`bean-worker`** | [cmd/bean-worker/main.go](../../cmd/bean-worker/main.go) | 跨机无头执行器：设备配对、查询可认领任务、独立 worktree 执行（`run-once`/`run-pty`）、本地附着宿主（`attach`）、后台守护 | **禁止依赖 `github.com/jackc/pgx/v5`** |

## 2. 凭据与本地配置文件契约

- 客户端配置统一存放在 `~/.bean/profile.json`（权限 `0600`，结构定义见 [internal/profile/profile.go](../../internal/profile/profile.go)），由 `bean login` 写入、`bean doctor` 诊断。
- `profile.json` 字段覆盖：`schema_version`（固定 `1`）、`server_url`、`token`、`prefix_key`（默认 `ctrl+b`，在 `$TMUX` 下未显式配置时自动避让为 `ctrl+a`）、`qbase.vault_dir`、`review` 与 `ssh_targets`（禁止包含 shell 语法）。
- 环境变量 `BEAN_ADDR` 与 `BEAN_TOKEN` 可在运行时覆盖 profile 中的服务端地址与令牌；凭据绝不从 `qbase` vault 读取。
- 服务端令牌强约束（[internal/control/http.go](../../internal/control/http.go)）：`BEAN_OWNER_TOKEN` 与 `BEAN_MAIN_TOKEN` 必须互异且不少于 32 字节；启用 worker 时 `BEAN_WORKER_TOKEN` 同样必须独立且不少于 32 字节。

## 3. CLI 子命令契约（`master` @ `4edb66e5` 现状）

- **`bean`**：无参默认进入 `mux`；子命令包括 `mux`、`login`、`doctor`、`qbase`、`brain`（`sync`）、`ctl`（`call`/`get`/`post`/`put`/`profile`）、`version`。
- **`bean-worker`**：子命令包括 `pair`、`run-once`、`run-pty`、`attach`、`eligible-runs`、`daemon`、`version`。
- **`bean-server`**：核心职责为 `serve`、`version`、`mcp`。

## 4. 已知偏差（待收口）

- `[源码核对]` [cmd/bean-server/main.go](../../cmd/bean-server/main.go) 仍保留过渡期子命令 `mux`、`qbase`、`worker`、`init`、`projects`、`work-note`、`devices` 并导入 `internal/mux`；待对应能力完全收敛到 `bean` / `bean-worker` 后剥离。
- `[源码核对]` [cmd/bean-worker/main.go](../../cmd/bean-worker/main.go) 的 `daemon` 子命令当前仅循环执行 `ListEligibleRuns`，尚未自动 `claim` 并拉起执行，跟踪见 [docs/backlog.md](../backlog.md)。
