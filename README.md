<div align="center">

<picture>
  <source media="(prefers-reduced-motion: reduce)" srcset="docs/assets/bean-agent-hero.png">
  <img alt="BeanAgent" src="docs/assets/bean-agent-hero.gif" width="896">
</picture>

<br>

### 可自由编排的多 Agent 异步工程工作台与个人助理底座

**Deterministic Multi-Agent Async Engineering Workbench & Personal Assistant Foundation**

<p>
  <a href="https://github.com/16deng/bean-agent/actions/workflows/ci.yml">
    <img alt="CI" src="https://github.com/16deng/bean-agent/actions/workflows/ci.yml/badge.svg?branch=master">
  </a>
  <img alt="Go 1.25+" src="https://img.shields.io/badge/Go-1.25%2B-00ADD8?style=flat-square&logo=go&logoColor=white">
  <img alt="PostgreSQL 17" src="https://img.shields.io/badge/PostgreSQL-17-336791?style=flat-square&logo=postgresql&logoColor=white">
  <img alt="3-Role Decoupled" src="https://img.shields.io/badge/Architecture-3--Role%20Decoupled-10B981?style=flat-square">
  <img alt="Zero pgx Client & Worker" src="https://img.shields.io/badge/Client%20%26%20Worker-Zero%20pgx%2Fv5-059669?style=flat-square">
  <img alt="Codebase Metrics" src="https://img.shields.io/badge/Go%20LOC-35.2k%20%2B%2030.6k%20Tests-0F172A?style=flat-square">
</p>

<p>
  用 <strong>PostgreSQL 强一致状态机</strong>、<strong>私有隔离树无网验卷</strong>、<strong>本地原子 Outbox</strong> 与 <strong>外部 Coding Harness 复用</strong>，<br>
  把“让模型写代码”变成<strong>可审计、可恢复、防越界、不覆盖手改</strong>的确定性异步工程流水线。
</p>

<p>
  <a href="#核心亮点">核心亮点</a> ·
  <a href="#系统架构">系统架构</a> ·
  <a href="#确定性交付流水线">交付流水线</a> ·
  <a href="#硬核工程设计">硬核工程设计</a> ·
  <a href="#方案对比">方案对比</a> ·
  <a href="#能力现状与演进路线">现状与路线图</a> ·
  <a href="#快速上手">快速上手</a> ·
  <a href="#文档与知识库">文档与知识库</a> ·
  <a href="#开发与测试">开发与测试</a>
</p>

</div>

---

## 核心亮点

<table>
  <tr>
    <td width="25%" valign="top">
      <strong>🏛️ 三角色严格解耦</strong><br><br>
      拆分为 <code>bean</code>、<code>bean-server</code>、<code>bean-worker</code> 三个极简依赖 Go 二进制。客户端与执行器<strong>零 <code>pgx/v5</code> 依赖</strong>，控制面独占 PostgreSQL 与 loopback 监听。
    </td>
    <td width="25%" valign="top">
      <strong>🔒 确定性验卷护栏</strong><br><br>
      绝不轻信“模型说做完了”。方案按 SHA-256 冻结，任务在私有临时 Git 隔离树中运行，交卷前经<strong>路径白名单 + 无网络沙箱命令 + 服务端二次核对</strong>。
    </td>
    <td width="25%" valign="top">
      <strong>🛡️ 崩溃与并发免疫</strong><br><br>
      全局偏序锁彻底杜绝跨表死锁；30s 心跳失租必阻断写回；本地原子 Outbox 断网补交绝不重跑模型；合入遇手改冲突<strong>自动切新分支</strong>。
    </td>
    <td width="25%" valign="top">
      <strong>🧩 开放复用外部 Harness</strong><br><br>
      不造封闭工具循环，复用成熟 Coding CLI（Claude/DeepSeek 兼容端点、CodeBuddy、Codex、OpenCode 等），凭据仅留本机，演进向 Web 工作台与 Personal Agent。
    </td>
  </tr>
</table>

> 量化基线（`4edb66e5` 源码实测，详见 [.dev/PROJECT.md](.dev/PROJECT.md)）：**17 个分层 `internal/...` Go 包**、**35,234 行非测试代码 / 30,609 行测试代码**（测试代码比近 1:1），核心第三方依赖仅 `pgx/v5`、`chzyer/readline`、`rivo/uniseg` 与 `golang.org/x`。

---

## 系统架构

BeanAgent 采用**控制面单一事实源 + 跨机无头执行 + 轻客户端/Web 交互**的三层拓扑，所有高风险状态流转收口至 PostgreSQL 事务：

```mermaid
flowchart LR
    subgraph Client["交互层（零 PostgreSQL 依赖）"]
        CLI["bean 轻客户端\n(mux · login · doctor · brain · qbase · ctl)"]:::client
        Web["本地 Web 工作台\n(阶段 2 规划 · 127.0.0.1)"]:::planned
    end

    subgraph Control["控制面与唯一事实源"]
        Server["bean-server\n(默认 127.0.0.1:8389 · V2 API · Inbox · Brain · MCP 桥)"]:::control
        PG[("PostgreSQL 17\n(全局偏序锁 · 不可变迁移摘要)")]:::db
        Server <--> PG
    end

    subgraph Exec["执行层（零 PostgreSQL 依赖 · 支持跨机）"]
        Worker["bean-worker\n(私有隔离树 · 30s 心跳 · 原子 Outbox · PTY / SSH Attach)"]:::exec
        Harness["外部 Coding Harnesses\n(阶段 1 统一驱动：Claude / DeepSeek 端点 · CodeBuddy · Codex · OpenCode)"]:::planned
        Worker <-.->|"阶段 1 · 统一驱动"| Harness
    end

    CLI <-->|"HTTP / Bearer Token"| Server
    Web -.->|"阶段 2 · HTTP"| Server
    Worker <-->|"HTTP / Device Ticket"| Server

    classDef client fill:#0f172a,stroke:#38bdf8,stroke-width:1.5px,color:#f1f5f9
    classDef control fill:#064e3b,stroke:#10b981,stroke-width:2px,color:#ecfdf5
    classDef db fill:#1e293b,stroke:#60a5fa,stroke-width:1.5px,color:#e2e8f0
    classDef exec fill:#0f172a,stroke:#34d399,stroke-width:1.5px,color:#ecfdf5
    classDef planned fill:#1e293b,stroke:#94a3b8,stroke-dasharray: 5 4,color:#cbd5e1
```

| 角色 | 包入口 | 核心职责 | 强制边界 |
| :--- | :--- | :--- | :--- |
| **`bean`** | [cmd/bean/main.go](cmd/bean/main.go) | 开发者轻客户端：真终端工作台（`mux`）、登录与环境诊断（`login`/`doctor`）、Central Brain 同步、可选 `qbase`、底层 `ctl` | **严禁引入 `github.com/jackc/pgx/v5`** |
| **`bean-server`** | [cmd/bean-server/main.go](cmd/bean-server/main.go) | 常驻控制面：独占 PostgreSQL、提供 V2 工作流 / Inbox / Brain HTTP API、失联巡检与本地受控 `mcp` 桥 | 独占数据库连接；`BEAN_ADDR` 强制 loopback（默认 `127.0.0.1:8389`） |
| **`bean-worker`** | [cmd/bean-worker/main.go](cmd/bean-worker/main.go) | 跨机无头执行器：设备配对（`pair`）、查询/执行（`eligible-runs`/`run-once`/`run-pty`）、远端接管（`attach`）与后台守护（`daemon`） | **严禁引入 `github.com/jackc/pgx/v5`** |

> 完整角色契约与过渡期子命令说明见 [docs/spec/three-roles.md](docs/spec/three-roles.md)。

---

## 确定性交付流水线

BeanAgent 的核心护城河不是“调通大模型 API”，而是**把一次 AI 编码从起草到落盘的每个失控点都锁进确定性状态机**：

```mermaid
flowchart LR
    S1["1. 方案冻结\n(revision + SHA-256)"]:::step --> S2["2. DAG 幂等派工\n(锁定上游交付哈希)"]:::step
    S2 --> S3["3. 私有隔离树执行\n(30s 心跳防失租)"]:::step
    S3 --> S4["4. 无网沙箱验卷\n(路径白名单 + checks)"]:::gate
    S4 --> S5["5. 本地原子 Outbox\n(先落盘再补交 · 墓碑防重)"]:::step
    S5 --> S6["6. 跨设备独立审查\n(执行设备 != 审查设备)"]:::gate
    S6 --> S7["7. 6 类决策 Inbox\n(同事务建单 · Smart Snooze)"]:::step
    S7 --> S8["8. 防冲突安全签收\n(手改冲突自动切分支)"]:::ok

    classDef step fill:#0f172a,stroke:#38bdf8,stroke-width:1.5px,color:#f1f5f9
    classDef gate fill:#064e3b,stroke:#34d399,stroke-width:2px,color:#ecfdf5
    classDef ok fill:#14532d,stroke:#4ade80,stroke-width:2px,color:#f0fdf4
```

---

## 硬核工程设计

| 工程难题 | BeanAgent 解决方案 | 源码锚点 |
| :--- | :--- | :--- |
| **多端并发写与 TOCTOU 漂移** | 放弃 `SKIP LOCKED` 猜赌，全链路 `ReadCommitted` + **全局严格偏序锁**；方案批准绑定规范化 JSON 的 SHA-256，全链路校验 `(revision, digest)`，失配一律 `409`；启动校验 `bean_migration_digests` 禁止篡改历史迁移 | [workflow_claim.go](internal/store/postgres/workflow_claim.go) · [migrations.go](internal/store/postgres/migrations.go) |
| **失租竞态与断网重跑大模型** | 后台 30s 心跳守卫在退出时严格按 `stop() → wait → context.Cause` 回收，控制面拒签永远覆盖并发完成的 `work`；交卷走**目录锁 + `.saving-*` 原子改名 + `sha256` 墓碑**本地 Outbox，断网仅补交 HTTP | [heartbeat.go](internal/workerengine/heartbeat.go) · [outbox/workflow.go](internal/outbox/workflow.go) |
| **越界修改与覆盖用户手改** | 借助 `WithWorkflowBase` 在私有临时仓签出隔离工作树，交卷前后双端逐路径校验（拒绝 `..`、绝对路径、`.git`）+ **无网络沙箱**跑完 `checks`；合入主工作区遇手改冲突自动切新分支保留交付 | [workflow_edits.go](internal/workspace/workflow_edits.go) · [workflow_completion.go](internal/store/postgres/workflow_completion.go) · [deliver_linux.go](internal/mux/deliver_linux.go) |
| **多 Agent 注意力过载** | 常规日志不打扰，以 **6 类人类决策白名单**（`approval_required` / `agent_blocked` / `awaiting_accept` / `review_failed` / `run_failed` / `pr_attention`）+ 活跃去重索引 + Smart Snooze 收口高信号提醒；核心执行失败 / 阻塞 / 审查拒绝 / 无审查待签路径已同事务写入 `inbox_items`（其余 3 处触发与 `pr_attention` 随阶段 1 / 4 补齐） | [zzz_rd05_inbox.sql](internal/store/postgres/zzz_rd05_inbox.sql) · [inbox.go](internal/store/postgres/inbox.go) |
| **知识注入污染与安全逃逸** | Central Brain 永不污染业务仓库（单卡 ≤ 1536B / 单项目 ≤ 15 张 / `If-Match` 乐观锁同步）；`qbase` 采用 POSIX `openat` + `O_NOFOLLOW` + `Nlink == 1` 防符号/硬链接逃逸；任务知识按 8192B 预算**超限报错、绝不硬截断规则文本** | [card.go](internal/brain/card.go) · [vault_unix.go](internal/qbase/vault_unix.go) |
| **严格鉴权与最小授权面** | `owner` / `main` / `worker` / `Device` 四角色隔离，全部令牌独立且 ≥ 32 字节，请求体默认 16 KiB + `DisallowUnknownFields`；本地 MCP 工具桥**严禁暴露方案批准与交付签收工具** | [control/http.go](internal/control/http.go) · [mcp/server.go](internal/mcp/server.go) |

<details>
<summary><strong>📐 展开查看：PostgreSQL 全局偏序锁层级与防死锁约定</strong></summary>

所有跨表写事务统一采用 `pgx.ReadCommitted`，并严格按以下单调层级获取行锁，杜绝 AB-BA 死锁（详细锁表与 API 映射见 [.dev/tech/pg-lock-order.md](.dev/tech/pg-lock-order.md)）：

1. **线程 / 设备层**：`bean_v2_thread`（`lockThread` 串行化主会话换主 / `lockWorkflowDevice` 串行化设备吊销）
2. **项目层**：`bean_projects`（`lockWorkflowProject` 串行化方案修订分配、批准与派工）
3. **业务实操层**：`bean_v2_issues` / `bean_v2_runs` / `bean_v2_deliveries` / `inbox_items`（`FOR UPDATE OF i, r` 或 `i, r, d`）
4. **只读固定上游快照**：对上游已签收交付与共享笔记取 `FOR SHARE`

> 在阶段 1（[SPEC-01](docs/planning/agent-runtime-skills-daemon.md)）引入 `runtimes` / `skills` / `agents` 后，偏序扩展为 `bean_v2_thread → runtimes(asc) → skills(asc) → agents(asc) → projects(asc) → 业务表`，同时对所有写入 `target_agent_id` 的路径预先 `FOR SHARE` 锁定 `bean_v2_agents`，从根源消除 PostgreSQL 外键隐式 `FOR KEY SHARE` 与 `PUT/DELETE /v2/agents` 的 `40P01` 死锁环。

</details>

<details>
<summary><strong>🚑 展开查看：断网 / 失租 / 并发手改冲突故障恢复矩阵</strong></summary>

| 故障场景 | 传统脚本常见后果 | BeanAgent 确定性处理 |
| :--- | :--- | :--- |
| 执行完成但控制面断网 / 返回 `UNKNOWN` | 重跑大模型或直接丢交付 | 交付先经目录锁原子写入 `sha256` + `completion.json`，恢复连接后按同一幂等键纯 HTTP 补交，确认后保留 `sha256` 墓碑防重复 |
| Worker 进程僵死或心跳超时失联 | 任务永远卡在 `running` 或被盲目自动重试 | 服务端失联巡检加锁复核后转 `needs_check`，待人工核对已停机后通过 `execute-retry` 沿用精确原上游输入重试 |
| 失联旧 Worker 复活并尝试写回旧结果 | 静默覆盖新版本代码 | 服务端按 Attempt 与状态校验：对已标 `needs_check` 或所属方案已 `superseded` 的迟到交付仅归档留证（返回 `200` 但绝不修改活跃状态或 `current_delivery_id`）；若已存在更新 Attempt 或状态不符则直接返回 `409`（`wrong_state`）拒绝写回 |
| 签收合入补丁时开发者已修改同一文件 | `git apply` 强盖手改或报错丢失补丁 | 自动保留用户主工作区手改，并切出独立分支落盘本次已签收交付 |

</details>

---

## 方案对比

| 维度 | 普通终端多窗包装（tmux / Wrapper） | 轻量看板编排（Multica 风格） | **BeanAgent** |
| :--- | :--- | :--- | :--- |
| **交互与多任务组织** | 多窗格手切，缺任务 DAG 与签收记录 | Project + Issue 看板、具名 Agent 与 Skills 体验流畅 | 保留终端与 SSH 接管，阶段 1–2 对齐 Multica 具名 Agent / `quick-issues` / 本地 Web 体验 |
| **底层模型与 Harness** | 托管原生 CLI | 托管原生 CLI（Runtime） | **同样复用外部成熟 CLI**（Claude/DeepSeek 端点、CodeBuddy、Codex、OpenCode 等），禁底层原生子编排器 |
| **交付边界与验卷** | 依赖模型自觉，易误改仓库 | 偏轻约束，依赖 PR/人工后验 | **SHA-256 方案冻结 + 私有隔离树 + 路径边界 + 无网沙箱检查 + 服务端复核** |
| **跨设备独立审查** | 无 | 弱约束 | **数据库复合外键强绑定 + 执行/审查设备物理隔离** |
| **崩溃与并发手改容错** | 断线易丢态、易盖手改 | 依赖外层重试 | **PG 全局偏序锁 + 30s 心跳覆盖 + 本地原子 Outbox + 手改冲突切分支** |
| **知识库与防串味** | 手动粘贴或塞爆上下文 | 复用 CLI 本地会话（易遇旧配置过时或跨任务串味） | **Central Brain 乐观锁 + `qbase` POSIX 安全读取 + 预算不截断 + 阶段 1 Freshness Gate** |

---

## 能力现状与演进路线

本文严格区分**已落地基线能力**与**规划/推进中的演进阶段**，绝不把拟建能力写成现状。

### 已落地基线（现行源码可用）

- ✅ **三角色解耦与本地配置**：`bean` / `bean-server` / `bean-worker` 三二进制、`~/.bean/profile.json`（`0600` 权限）、单机 [docker-compose.yml](docker-compose.yml) 栈；
- ✅ **PostgreSQL 确定性工作流（V2）**：方案起草与 SHA-256 批准冻结、Issue 8 态与 DAG 依赖解锁、Run 6 态幂等派工、独立设备审查、返工与失联核对重试、多交付组合验卷与签收；
- ✅ **6 类决策 Inbox 与在途纠偏**：`inbox_items` 6 类白名单、活跃去重索引、Smart Snooze 与控制面 HTTP API（`master` 主干已于 PR #248 进一步合入在途纠偏队列 `run_steers` 与 Worker WAL）；
- ✅ **Worker 可靠执行基础**：私有临时仓库隔离树、路径白名单与无网络沙箱验卷、30s 心跳守卫、本地原子 Outbox、任务预取、Headless PTY 状态心跳与 `bean-worker attach`、单槽零上下文 `WarmPool`；
- ✅ **知识库与受控工具桥**：Central Brain 记忆卡与乐观锁跨机同步、`qbase` POSIX 安全导入/导出、本地受控 MCP 工具桥（严禁暴露批准与签收工具）。

### 四阶段演进路线（详见 [docs/roadmap.md](docs/roadmap.md)）

| 阶段 | 状态 | 核心目标 | 设计与追踪 |
| :--- | :--- | :--- | :--- |
| **阶段 1** | 🚧 **设计定稿 · 切片推进中** | `Runtime` 自动登记 + `SKILL.md` 技能库 + 具名 `Agent` 点名指派 + `quick-issues` 单任务直建 + 单进程多槽 `bean-worker daemon` 自动拉单执行 + 外部 Harness 统一驱动（Claude/DeepSeek 兼容端点、CodeBuddy、Codex、OpenCode 等）+ 热会话 Freshness Gate + 补齐 3 处 Inbox 同事务触发 | [SPEC-01 详细设计](docs/planning/agent-runtime-skills-daemon.md) |
| **阶段 2** | 🗺️ 规划中 | 轻量本地 `127.0.0.1` Web 工作台（对齐 Multica 体验）：Projects/Issue 子任务树看板、Agents/Runtimes/Skills 编排、6 类决策 Inbox、Split Diff 一键签收与返工评注、项目知识库（Brain / `qbase`）挂载视图、远端 `ssh attach` 入口 | [Roadmap 阶段 2](docs/roadmap.md) · [Backlog](docs/backlog.md) |
| **阶段 3** | 🗺️ 规划中 | 顶层 **Personal Agent**（`scope='global'` 跨项目个人技术助理，复用同一套 Agent/Skill/知识库/受控调度工具原语，不拥有替 Owner 审批高风险方案或自动签收的越权工具） | [Roadmap 阶段 3](docs/roadmap.md) |
| **阶段 4** | 🗺️ 规划中 | `issue_prs`（GitHub ETag 轮询防乱序）、`qbase` 自动章节切块与归档、`systemd`/`launchd` 自启、`bean-server` 过渡子命令收口与终端底座治理 | [Roadmap 阶段 4](docs/roadmap.md) · [Backlog](docs/backlog.md) |

> 当前说明：现行 `bean-worker daemon` 基线仅定时轮询 `eligible-runs`，完整自动认领与外部 Harness 驱动随阶段 1 切片逐步落地；完整运行端与 PostgreSQL 集成测试聚焦 **Linux / WSL**。

---

## 快速上手

### 环境要求

- **操作系统**：Linux 或 Windows WSL（macOS 可运行基础构建与非临时 PostgreSQL 单元测试）
- **工具链**：Go `1.25.0+`、Git
- **数据库**：Docker Compose（Linux `host` 网络模式）或本地 PostgreSQL 服务端工具（`initdb`、`pg_ctl`、`postgres`）

### 1. 构建三角色二进制（产物写入 `.gitignore` 已忽略的 `out/bin/`）

```sh
git clone https://github.com/16deng/bean-agent.git
cd bean-agent
go build -o ./out/bin/bean ./cmd/bean
go build -o ./out/bin/bean-server ./cmd/bean-server
go build -o ./out/bin/bean-worker ./cmd/bean-worker
./out/bin/bean version
```

### 2. 生成控制面令牌并启动服务

`BEAN_OWNER_TOKEN`、`BEAN_MAIN_TOKEN`（以及可选的 `BEAN_WORKER_TOKEN`）必须**互不相同且长度不少于 32 字节**；控制面强制仅监听 loopback（默认 `127.0.0.1:8389`）。先在当前 Shell 导出独立随机令牌（48 字节）：

```sh
export BEAN_OWNER_TOKEN="$(openssl rand -hex 24)"
export BEAN_MAIN_TOKEN="$(openssl rand -hex 24)"
```

**方式 A：Linux 下使用 Docker Compose 一键启动 PostgreSQL + `bean-server`（推荐）**

```sh
export BEAN_DB_PASSWORD='replace-with-strong-db-password'
docker compose up -d --build
```

配置细节见 [docker-compose.yml](docker-compose.yml)。

**方式 B：直接连接本机已有 PostgreSQL 启动 `bean-server`**

```sh
BEAN_ADDR=127.0.0.1:8389 \
BEAN_DATABASE_URL='postgres://bean:password@127.0.0.1:5432/bean?sslmode=disable' \
./out/bin/bean-server serve
```

### 3. 配置轻客户端并自检

```sh
./out/bin/bean login --server http://127.0.0.1:8389 --token "$BEAN_OWNER_TOKEN"
./out/bin/bean doctor
```

常用客户端子命令（`./out/bin/bean --help`）：
- `bean` / `bean mux ...`：进入持久化真终端工作台与会话管理；
- `bean brain sync`：同步当前项目 Central Brain 记忆卡；
- `bean qbase ...`：可选本地 Obsidian / Markdown Vault 导入与导出；
- `bean ctl ...`：底层控制面 HTTP 调试入口。

### 4. 配对与运行 `bean-worker`

在执行机通过一次性配对信封兑领设备票据（流程与准入说明见 [docs/device-pairing.md](docs/device-pairing.md)）：

```sh
./out/bin/bean-worker pair --url http://127.0.0.1:8389 --state ~/.bean/worker-state < pairing-envelope.json
```

> 提示：`--state` 必须指向尚不存在的新目录；现行基线下运行本地工作流执行任务需按 [docs/device-pairing.md](docs/device-pairing.md) 在 `bean-server serve` 侧显式配置准入。配对完成后可使用 `bean-worker eligible-runs`、`run-once`、`run-pty` 与 `attach <session>`；完整无人值守多 Runtime `daemon` 随阶段 1 切片 3/4 交付。

---

## 文档与知识库

本仓库采用 **`.dev/` 仓内 LLM Wiki + OpenSpec 分层文档治理 + `AGENTS.md` 双子代理闭环工程规范**：

| 维度 | 推荐入口 |
| :--- | :--- |
| **仓内知识库（AI 与开发者共用）** | [.dev/Index.md](.dev/Index.md) · [源码全景](.dev/PROJECT.md) · [PG 锁序与 API 地图](.dev/tech/pg-lock-order.md) · [Worker/Outbox/Brain](.dev/tech/worker-outbox-brain.md) |
| **路线图与活跃设计 Spec** | [docs/roadmap.md](docs/roadmap.md) · [阶段 1 详细设计 SPEC-01](docs/planning/agent-runtime-skills-daemon.md) · [活跃计划规范](docs/planning/README.md) · [Backlog](docs/backlog.md) |
| **现行生效系统契约（Living Specs）** | [docs/spec/README.md](docs/spec/README.md)（[三角色](docs/spec/three-roles.md) · [工作流与 Inbox](docs/spec/workflow-and-inbox.md) · [Worker 与记忆](docs/spec/worker-and-memory.md) · [Mux 终端](docs/spec/mux-terminal-ux.md)） |
| **架构蓝图与基线体检** | [v3 架构蓝图](docs/architecture-v3.md) · [2026-12-25 仓库与体验基线](docs/reviews/2026-12-25-repo-and-ux-baseline.md) |
| **专题与历史闭环手册** | [文档总索引](docs/README.md)（[设备配对](docs/device-pairing.md) · [CodeBuddy Worker](docs/workspace-codebuddy-worker.md) · [MCP 工具桥](docs/mcp-tool-bridge.md) · [迁移摘要](docs/migration-digests.md)） |

---

## 开发与测试

```sh
# 1. 基础构建、go vet 与单元测试
bash ci/check_go.sh

# 2. 验证三角色数据库依赖隔离（两条命令均应无输出）
go list -deps ./cmd/bean | grep pgx || true
go list -deps ./cmd/bean-worker | grep pgx || true

# 3. 完整临时 PostgreSQL 集成测试（Linux/WSL，非 root 用户运行）
bash ci/check_go.sh --postgres
# 如 pg_config 不在 PATH，可指定 PG_BIN=/usr/lib/postgresql/16/bin bash ci/check_go.sh --postgres

# 4. 文档相对链接、闭合围栏与 JSON 校验（需 Python 3.12+ 并按 ci/README.md 安装 ci/requirements.txt）
python3 ci/check_docs.py
```

### 工程开发规范

- **一闭环一窄分支 + 双子代理验收**：每个改动在独立分支完成后，须依次通过未参与实现的**独立测试子代理复测**与**独立审查子代理评审**，证据绑定候选提交 SHA，详见 [AGENTS.md](AGENTS.md) 与 [ci/README.md](ci/README.md)。
- **数据库迁移不可变**：服务启动校验 `bean_migration_digests` 中已登记 SQL 的 SHA-256，严禁篡改历史迁移文件（[docs/migration-digests.md](docs/migration-digests.md)）。
- **依赖边界红线**：`cmd/bean` 与 `cmd/bean-worker` 保持零 `github.com/jackc/pgx/v5` 依赖。
