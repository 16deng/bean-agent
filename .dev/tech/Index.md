# 技术专题索引（`.dev/tech/`）

> 返回总入口：[../Index.md](../Index.md) ｜ 项目全景：[../PROJECT.md](../PROJECT.md)

本目录收录按模块切分的技术地图，所有路径、函数名、SQL 表名与问题定位均基于 `master` @ `4edb66e5` 逐项核对。

| 专题页 | 解决什么问题 | 适用场景 |
| :--- | :--- | :--- |
| [code-tracing.md](code-tracing.md) | 跨包依赖关系图 + 两步追代码法 + 3 条高频主链路端到端追踪 | 接手陌生模块、定位一次请求或按键的完整路径 |
| [pg-lock-order.md](pg-lock-order.md) | 11 份 SQL 迁移、摘要防篡改、全局偏序锁、HTTP 控制面路由全表、Inbox 事务联动现状 | 修改数据库 Schema、新增/修改 API、排查并发锁死或事务边界 |
| [mux-render-and-input.md](mux-render-and-input.md) | `internal/mux` 文件地图、四态输入机、分层状态防抖、Daemon/SSH 接管协议与 **6 个已核实体验坑位** | 修复终端 UX Bug、拆分 `tui_linux.go`、升级 VT 或渲染链路 |
| [worker-outbox-brain.md](worker-outbox-brain.md) | Worker 心跳竞态回收、Outbox 原子落盘与墓碑、WarmPool 护栏、Central Brain 同步、`qbase` POSIX 安全、MCP 权限边界 | 修改 Worker 执行/补交、记忆注入与同步、知识库导入导出或 MCP 工具 |

## 专题写作约定

1. **只写可回查锚点**：引用具体文件路径与函数/类型名，不写模糊概括。
2. **区分“设计如此”与“现存缺陷”**：已知半成品与 Bug 单独成节，并同步挂入 [docs/backlog.md](../../docs/backlog.md)。
3. **控制篇幅**：单页聚焦一个技术域，避免把 `.dev/tech/` 写成流水账。
