# 现行系统契约（Living Specs）

> 返回总索引：[../../.dev/Index.md](../../.dev/Index.md) ｜ 路线图：[../roadmap.md](../roadmap.md) ｜ 活跃计划：[../planning/README.md](../planning/README.md)

本目录保存 BeanAgent **当前已生效的稳定契约与架构不变量**（对照 OpenSpec 的 `specs/` 层）。本目录**不放任务进度流水**；每次活跃计划（`docs/planning/<slug>.md`）验收收口后，必须把稳定变更回写到本目录再归档原计划。

## Spec 清单

| 规范文档 | 覆盖范围 | 对应 `.dev/tech/` 源码地图 |
| :--- | :--- | :--- |
| [three-roles.md](three-roles.md) | `bean` / `bean-server` / `bean-worker` 三角色职责、依赖铁律、配置边界与 CLI 契约 | [PROJECT.md](../../.dev/PROJECT.md) · [code-tracing.md](../../.dev/tech/code-tracing.md) |
| [workflow-and-inbox.md](workflow-and-inbox.md) | `v2` 工作流状态机、方案 SHA-256 冻结、DAG 接力、独立审查、PG 锁序与 6 类决策 Inbox 契约 | [pg-lock-order.md](../../.dev/tech/pg-lock-order.md) |
| [mux-terminal-ux.md](mux-terminal-ux.md) | `bean` 终端交互硬合同（退出恢复、动态前缀键、复制/鼠标、状态探测防抖、SSH 接管） | [mux-render-and-input.md](../../.dev/tech/mux-render-and-input.md) |
| [worker-and-memory.md](worker-and-memory.md) | Worker 心跳、Outbox 补交、WarmPool 零上下文、Central Brain、三层知识预算、`qbase` 与 MCP 边界 | [worker-outbox-brain.md](../../.dev/tech/worker-outbox-brain.md) |

## 口径规则

1. 每份 Spec 明确标注**已生效契约**与**当前代码偏差（已知缺口）**，绝不把规划中未实现的能力写成已上线现状。
2. 历史 `docs/ba-*.md` 闭环说明书保留作验收背景参考，与本目录冲突时以**当前源码 + 本目录**为准。
