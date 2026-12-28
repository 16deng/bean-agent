<div align="center">

# BeanAgent

**可自由编排的多 Agent 异步工程工作台与个人助理底座**

把 **PostgreSQL 确定性工作流与验卷护栏**、**外部成熟 Coding Harness 复用** 与 **零污染项目知识库** 结合在一起：
自由编排不同模型与专业 Skill 的分工，让多 Agent 在独立隔离树中异步干活、确定性验卷、经人类决策 Inbox 签收交付。

[核心理念](#核心理念) · [系统架构](#系统架构) · [能力现状与演进路线](#能力现状与演进路线) · [快速上手](#快速上手) · [文档与知识库](#文档与知识库) · [开发与测试](#开发与测试)

[![CI](https://github.com/16deng/bean-agent/actions/workflows/ci.yml/badge.svg?branch=master)](https://github.com/16deng/bean-agent/actions/workflows/ci.yml)

</div>

---

## 核心理念

传统终端多 Agent 协同往往陷入两个极端：要么纯靠人工在多个黑框终端里反复复制粘贴上下文，要么把调度、工具循环和模型深度写死在黑盒编排框架里，既难换模型又无法保证代码交付边界。

BeanAgent 的设计坚持三条原则：

1. **平台提供可组合原语，不写死角色与流程**
   提供 `Project / Issue DAG`、`Runtime`、`Skill`、`Agent`、`Knowledge`、`Gate` 等基础原语，由开发者按需编排（例如强推理模型负责需求分析、任务拆解与调度，高性价比模型负责编码或独立代码审查），并关闭底层 CLI 的原生子编排器，将调度权收口到平台层。
2. **直接复用外部成熟 Harness，不重复造轮子**
   不自研封闭的大模型 Tool-Calling 循环，统一托管成熟的外部编码 CLI（如 Claude Code 兼跑 Anthropic 与 DeepSeek Anthropic 兼容端点、CodeBuddy CLI、Codex AppServer、OpenCode、Pi、Antigravity `agy` 及自定义 CLI）。模型 API Key 与端点配置仅保存在 Worker 本机环境，绝不写入 PostgreSQL。
3. **确定性 Harness 与可靠性护城河（绝不轻信“模型说做完了”）**
   - **方案版本与 SHA-256 冻结**：方案批准强绑定 `(revision, digest)`，全链路防 TOCTOU 漂移；
   - **独立隔离树 + 无网络验卷**：执行在私有临时 Git 工作树中进行，绝不触碰用户主工作区；交付前按路径范围与无网络沙箱命令双重复核；合入主工作区遇手改冲突自动切新分支，绝不覆盖用户手改；
   - **30s 心跳防失租 + 本地原子 Outbox**：断网只补交 HTTP 交付，绝不重跑大模型；心跳收到控制面拒签立即停止，绝不把失租结果写入 Outbox；
   - **独立审查与 6 类决策 Inbox**：执行设备与审查设备强隔离，杜绝自审自签；常规日志不刷屏，仅需人工拍板的 6 类事件进入决策 Inbox；
   - **零污染知识底座**：Central Brain 记忆卡（单卡 ≤ 1536B、单项目 ≤ 15 张、跨机 `If-Match` 乐观锁同步）+ `qbase`（POSIX `openat` + `O_NOFOLLOW` + `Nlink == 1` 安全读取）+ 方案冻结三层知识预算（超限报错，绝不硬截断规则文本）。

---

## 系统架构

BeanAgent 运行时拆分为三个职责单一、边界清晰的 Go 二进制：

```mermaid
flowchart LR
    subgraph Client["交互层（零 PostgreSQL 依赖）"]
        CLI["bean\n(轻客户端 · mux / login / doctor / brain / qbase / ctl)"]
        Web["本地 Web 工作台\n(阶段 2 规划 · 127.0.0.1)"]
    end

    subgraph Control["控制面与唯一事实源"]
        Server["bean-server\n(默认 127.0.0.1:8389 · V2 API / Inbox / Brain / MCP 桥)"]
        PG[("PostgreSQL\n(全局偏序锁 · 不可变迁移摘要)")]
        Server <--> PG
    end

    subgraph Exec["执行层（零 PostgreSQL 依赖 · 可跨机部署）"]
        Worker["bean-worker\n(隔离工作树 · 30s 心跳 · 原子 Outbox · PTY / SSH Attach)"]
        Harness["外部 Coding Harnesses\n(Claude / DeepSeek 端点 · CodeBuddy · Codex · OpenCode · Custom)"]
        Worker <--> Harness
    end

    CLI <-->|"HTTP / Bearer Token"| Server
    Web -.->|"阶段 2 · HTTP"| Server
    Worker <-->|"HTTP / Device Ticket"| Server
```

| 角色 | 包入口 | 核心职责 | 强制边界 |
| :--- | :--- | :--- | :--- |
| **`bean`** | [cmd/bean/main.go](cmd/bean/main.go) | 开发者本地轻客户端：真终端工作台（`mux`）、登录与环境诊断（`login`/`doctor`）、Central Brain 同步、可选 `qbase`、底层 `ctl` 调试 | **严禁引入 `github.com/jackc/pgx/v5`** |
| **`bean-server`** | [cmd/bean-server/main.go](cmd/bean-server/main.go) | 常驻控制面与事实源：独占 PostgreSQL、提供 V2 工作流 / Inbox / Brain HTTP API、失联巡检与本地受控 `mcp` 桥 | 独占数据库连接；`BEAN_ADDR` 强制 loopback（默认 `127.0.0.1:8389`） |
| **`bean-worker`** | [cmd/bean-worker/main.go](cmd/bean-worker/main.go) | 跨机无头执行器：设备配对（`pair`）、查询/执行（`eligible-runs`/`run-once`/`run-pty`）、远端接管（`attach`）与后台守护（`daemon`） | **严禁引入 `github.com/jackc/pgx/v5`** |

> 完整角色边界、凭据契约与过渡期子命令说明见 [docs/spec/three-roles.md](docs/spec/three-roles.md)。

---

## 能力现状与演进路线

本文严格区分**已落地基线能力**与**规划/实施中的演进阶段**，不将拟建能力描述为现状。

### 已落地基线（现行源码可用）

- **三角色解耦与配置管理**：`bean` / `bean-server` / `bean-worker` 三二进制拆分、`~/.bean/profile.json`（`0600` 权限）、单机 `docker-compose.yml` 栈；
- **PostgreSQL 确定性工作流（V2）**：方案起草与 SHA-256 批准冻结、Issue 8 态与 DAG 依赖解锁、Run 6 态幂等派工、独立设备审查、返工与失联核对重试、多交付组合验卷与签收；
- **6 类决策 Inbox 后端**：`approval_required`、`agent_blocked`、`awaiting_accept`、`review_failed`、`run_failed`、`pr_attention` 表结构、活跃去重索引、Smart Snooze 与控制面 HTTP API（`master` 主干已于 PR #248 进一步合入在途纠偏队列 `run_steers` 与 Worker WAL）；
- **Worker 可靠执行基础**：私有临时仓库隔离树、路径白名单与无网络沙箱验卷、30s 心跳守卫、本地原子 Outbox 落盘与补交、任务预取、Headless PTY 状态心跳与 `bean-worker attach`、单槽零上下文 `WarmPool`；
- **知识库与受控工具桥**：Central Brain 记忆卡与乐观锁跨机同步、`qbase` POSIX 安全导入/导出、本地受控 MCP 桥（不含批准与签收越权工具）。

### 四阶段演进路线（详见 [docs/roadmap.md](docs/roadmap.md)）

| 阶段 | 状态 | 核心目标 | 详细设计 / 追踪 |
| :--- | :--- | :--- | :--- |
| **阶段 1** | **设计定稿 · 切片推进中** | `Runtime` 自动登记 + `SKILL.md` 技能库 + 具名 `Agent` 点名指派 + `quick-issues` 单任务直建 + 单进程多槽 `bean-worker daemon` 自动拉单执行 + 外部 Harness 统一驱动（Claude/DeepSeek 兼容端点、CodeBuddy、Codex、OpenCode 等）+ 热会话 Freshness Gate + 补齐 3 处 Inbox 同事务触发 | [SPEC-01 详细设计](docs/planning/agent-runtime-skills-daemon.md) |
| **阶段 2** | 规划中 | 轻量本地 `127.0.0.1` Web 工作台（对齐 Multica 体验）：Projects/Issue 子任务树看板、Agents/Runtimes/Skills 编排、6 类决策 Inbox、Split Diff 一键签收与返工评注、项目知识库（Brain / `qbase`）挂载视图、远端 `ssh attach` 入口 | [Roadmap 阶段 2](docs/roadmap.md) · [Backlog](docs/backlog.md) |
| **阶段 3** | 规划中 | 顶层 **Personal Agent**（`scope='global'` 跨项目个人技术助理，复用同一套 Agent/Skill/知识库/受控调度工具原语，不拥有替 Owner 审批高风险方案或自动签收的越权工具） | [Roadmap 阶段 3](docs/roadmap.md) |
| **阶段 4** | 规划中 | `issue_prs`（GitHub ETag 轮询防乱序）、`qbase` 自动章节切块与归档、`systemd`/`launchd` 自启、`bean-server` 过渡子命令收口与终端底座治理 | [Roadmap 阶段 4](docs/roadmap.md) · [Backlog](docs/backlog.md) |

> 当前说明：现行 `bean-worker daemon` 基线仅定时轮询 `eligible-runs`，完整自动认领与外部 Harness 驱动按阶段 1 切片逐步落地；完整运行端与 PostgreSQL 集成测试聚焦 **Linux / WSL**。

---

## 快速上手

### 环境要求

- **操作系统**：Linux 或 Windows WSL（macOS 可运行基础构建与非临时 PostgreSQL 单元测试）
- **工具链**：Go `1.25.0+`、Git
- **数据库**：Docker Compose（Linux `host` 网络模式）或本地 PostgreSQL 服务端工具（`initdb`、`pg_ctl`、`postgres`）

### 1. 从源码构建三个二进制

```sh
git clone https://github.com/16deng/bean-agent.git
cd bean-agent
go build -o ./bin/bean ./cmd/bean
go build -o ./bin/bean-server ./cmd/bean-server
go build -o ./bin/bean-worker ./cmd/bean-worker
./bin/bean version
```

### 2. 启动本地控制面与 PostgreSQL

`BEAN_OWNER_TOKEN`、`BEAN_MAIN_TOKEN`（以及可选的 `BEAN_WORKER_TOKEN`）必须**互不相同且长度不少于 32 字节**；控制面仅监听本机 loopback（默认 `127.0.0.1:8389`）。

**方式 A：Linux 下使用 Docker Compose 一键启动（推荐）**

```sh
export BEAN_DB_PASSWORD='replace-with-strong-db-password'
export BEAN_OWNER_TOKEN="$(openssl rand -hex 24)"
export BEAN_MAIN_TOKEN="$(openssl rand -hex 24)"
docker compose up -d --build
```

配置细节见 [docker-compose.yml](docker-compose.yml)。

**方式 B：直接连接本机已有 PostgreSQL 启动 `bean-server`**

```sh
BEAN_ADDR=127.0.0.1:8389 \
BEAN_DATABASE_URL='postgres://bean:password@127.0.0.1:5432/bean?sslmode=disable' \
BEAN_OWNER_TOKEN="$BEAN_OWNER_TOKEN" \
BEAN_MAIN_TOKEN="$BEAN_MAIN_TOKEN" \
./bin/bean-server serve
```

### 3. 配置轻客户端并运行诊断

```sh
./bin/bean login --server http://127.0.0.1:8389 --token "$BEAN_OWNER_TOKEN"
./bin/bean doctor
```

常用客户端子命令（`bean --help`）：
- `bean` / `bean mux ...`：进入持久化真终端工作台与会话管理；
- `bean brain sync`：同步当前项目 Central Brain 记忆卡；
- `bean qbase ...`：可选本地 Obsidian / Markdown Vault 导入与导出；
- `bean ctl ...`：底层控制面 HTTP 调试入口。

### 4. 配对与运行 `bean-worker`

在执行机通过一次性配对信封兑领设备票据（流程见 [docs/device-pairing.md](docs/device-pairing.md)）：

```sh
./bin/bean-worker pair --url http://127.0.0.1:8389 --state ~/.bean/worker-state < pairing-envelope.json
```

配对完成后，可使用 `bean-worker eligible-runs`、`bean-worker run-once`、`bean-worker run-pty` 与 `bean-worker attach <session>` 运行或接管任务；完整多 Runtime 无人值守 `bean-worker daemon` 详见阶段 1 设计 [docs/planning/agent-runtime-skills-daemon.md](docs/planning/agent-runtime-skills-daemon.md)。

---

## 文档与知识库

仓库采用 **`.dev/` 仓内知识库（LLM Wiki） + OpenSpec 分层文档体系**：

| 你想看什么 | 推荐入口 |
| :--- | :--- |
| **仓内知识库总图（AI 与开发者共用）** | [.dev/Index.md](.dev/Index.md) · [源码全景](.dev/PROJECT.md) · [PG 锁序与 API 地图](.dev/tech/pg-lock-order.md) |
| **产品路线图与待办债点** | [docs/roadmap.md](docs/roadmap.md) · [docs/backlog.md](docs/backlog.md) |
| **阶段 1 详细设计（当前主线）** | [docs/planning/agent-runtime-skills-daemon.md](docs/planning/agent-runtime-skills-daemon.md) · [活跃计划规范](docs/planning/README.md) |
| **现行生效系统契约（Living Specs）** | [docs/spec/README.md](docs/spec/README.md)（[三角色](docs/spec/three-roles.md) · [工作流与 Inbox](docs/spec/workflow-and-inbox.md) · [Worker 与记忆](docs/spec/worker-and-memory.md) · [Mux 终端](docs/spec/mux-terminal-ux.md)） |
| **架构蓝图与基线体检** | [v3 架构蓝图](docs/architecture-v3.md) · [2026-12-25 仓库与体验基线](docs/reviews/2026-12-25-repo-and-ux-baseline.md) |
| **专题与历史闭环手册** | [文档总索引](docs/README.md)（含 [设备配对](docs/device-pairing.md)、[CodeBuddy Worker](docs/workspace-codebuddy-worker.md)、[MCP 工具桥](docs/mcp-tool-bridge.md)、[迁移摘要说明](docs/migration-digests.md)） |

---

## 开发与测试

```sh
# 1. 基础构建、go vet 与单元测试
bash ci/check_go.sh

# 2. 完整临时 PostgreSQL 集成测试（Linux/WSL，非 root 用户运行）
bash ci/check_go.sh --postgres
# 如 pg_config 不在 PATH，可指定 PG_BIN=/usr/lib/postgresql/16/bin bash ci/check_go.sh --postgres

# 3. 文档相对链接、闭合代码围栏与 JSON 示例校验
python ci/check_docs.py
```

### 核心工程红线

- **闭环交付与双子代理验证**：一闭环一窄分支，经独立测试子代理复测与独立审查子代理评审后再推进下一项，详见 [AGENTS.md](AGENTS.md) 与 [ci/README.md](ci/README.md)。
- **数据库迁移不可变**：服务启动会核对 `bean_migration_digests` 中已登记 SQL 文件的 SHA-256，严禁修改历史迁移文件，详见 [docs/migration-digests.md](docs/migration-digests.md)。
- **依赖隔离**：`cmd/bean` 与 `cmd/bean-worker` 必须保持零 `github.com/jackc/pgx/v5` 依赖。
