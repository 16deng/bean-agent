# 账本评论只读列表（MIG-DISCUSS-01）

使用已配置的 owner 或 main 身份执行 `bean comments`，对应 `GET /v1/threads/ledger/comments`。两种身份看到相同的列表；Worker 被拒绝，不返回正文。

响应包含 `thread_id`（固定为 `ledger`）和 `comments`。列表只读取当前绑定数据库中的 `comment` 事件，按原始事件 `id` 降序最多返回 50 条。每条包含原始整数 `id`、`actor` 和 `body`；正文保留换行、空白和 `@mention`，重启不改变已有 ID。无评论时返回 `comments: []`。

原有 `bean comment` 写入及其回执不变；提及不会触发派工。`status` 和 #34 元数据协议不返回评论正文。本接口不提供翻页、搜索、跨项目读取或新写入操作。

验证：接入既定 CLI 和路由后，可用 `sh scripts/test-postgres.sh go test -race ./cmd/bean -run '^TestCommentFeed$'` 执行真实 PostgreSQL 用例。此处未运行测试；现有摘录未提供 `titleProject` 的定义，测试使用 `setup` 和隔离数据库，并在重启时启用合成 Worker 身份。
