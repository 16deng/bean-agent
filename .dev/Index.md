# BeanAgent 开发知识库总入口（LLM Wiki）

> 本目录是 BeanAgent 的**按需展开式工程索引**（基线：`master` @ `4edb66e5`）。新会话先读本页，再按当前改动面只展开 1～2 篇对应专题与 `docs/spec/` 真源，避免全仓重复翻源码。

## 最小阅读顺序（每轮开工前）

1. 先读全局交付红线：[AGENTS.md](../AGENTS.md)
2. 看项目全景、三角色边界与常用命令：[PROJECT.md](PROJECT.md)
3. 看长期目标与阶段退出条件：[roadmap.md](../docs/roadmap.md)（轻量候选见 [backlog.md](../docs/backlog.md)）
4. 看当前活跃变更：[docs/planning/README.md](../docs/planning/README.md)
5. 按本次改动领域，从下表**只展开所需专题与现行真源**。

## 按任务类型路由（按需展开）

| 本次要改什么 | 先看 `.dev/tech/` 地图 | 再核 `docs/spec/` 真源 | 主要代码入口 |
| :--- | :--- | :--- | :--- |
| 定位调用链 / 跨包依赖 / 新手上手 | [code-tracing.md](tech/code-tracing.md) | [three-roles.md](../docs/spec/three-roles.md) | [cmd/bean/main.go](../cmd/bean/main.go) · [cmd/bean-server/main.go](../cmd/bean-server/main.go) · [cmd/bean-worker/main.go](../cmd/bean-worker/main.go) |
| 控制面 HTTP API / 工作流状态机 / PG 迁移 / Inbox | [pg-lock-order.md](tech/pg-lock-order.md) | [workflow-and-inbox.md](../docs/spec/workflow-and-inbox.md) | [internal/control/http.go](../internal/control/http.go) · [internal/store/postgres/core.go](../internal/store/postgres/core.go) |
| `bean` 终端 TUI / VT 仿真 / 快捷键 / 鼠标 / Daemon / SSH 接管 | [mux-render-and-input.md](tech/mux-render-and-input.md) | [mux-terminal-ux.md](../docs/spec/mux-terminal-ux.md) | [internal/mux/tui_linux.go](../internal/mux/tui_linux.go) · [internal/mux/daemon_linux.go](../internal/mux/daemon_linux.go) · [internal/mux/vt.go](../internal/mux/vt.go) |
| `bean-worker` 抢单 / 心跳 / Outbox 补交 / 预取 / WarmPool | [worker-outbox-brain.md](tech/worker-outbox-brain.md) | [worker-and-memory.md](../docs/spec/worker-and-memory.md) | [internal/workerengine/heartbeat.go](../internal/workerengine/heartbeat.go) · [internal/outbox/workflow.go](../internal/outbox/workflow.go) |
| Central Brain 记忆卡 / 乐观锁同步 / `qbase` Vault / MCP 工具桥 | [worker-outbox-brain.md](tech/worker-outbox-brain.md) | [worker-and-memory.md](../docs/spec/worker-and-memory.md) | [internal/brain/card.go](../internal/brain/card.go) · [internal/qbase/vault_unix.go](../internal/qbase/vault_unix.go) · [internal/mcp/server.go](../internal/mcp/server.go) |
| 历史体检结论与已知技术债 | [2026-12-25 基线体检](../docs/reviews/2026-12-25-repo-and-ux-baseline.md) | [backlog.md](../docs/backlog.md) | [docs/reviews/README.md](../docs/reviews/README.md) |

## 目录结构约定

- [PROJECT.md](PROJECT.md)：项目定位、三角色二进制、17 个 `internal/...` Go 包职责、环境约束与验证命令。
- [tech/Index.md](tech/Index.md)：全部技术专题页索引。
- [docs/spec/README.md](../docs/spec/README.md)：现行稳定的系统契约（Living Specs，不放任务流水）。
- [docs/planning/README.md](../docs/planning/README.md)：活跃变更计划（OpenSpec 语义 `kebab-slug`）与收口归档规则。
- [docs/reviews/README.md](../docs/reviews/README.md)：带固定 SHA 与实测证据的冻结评审记录。

## 维护纪律

- `.dev/` 只记录**经源码核对的事实**、模块地图、不变量和已确认坑位；推断与待拍板项必须显式标注口径，不得冒充现状。
- 修改控制面路由、PG 迁移、锁顺序、终端交互状态机或三角色边界后，必须在同一闭环或收口时同步更新对应 `.dev/tech/` 与 `docs/spec/` 页面。
- 全部内部链接统一使用相对路径，并保证通过 [ci/check_docs.py](../ci/check_docs.py) 校验。
