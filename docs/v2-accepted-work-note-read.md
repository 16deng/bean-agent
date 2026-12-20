# 读取 owner 已签收交付的精确工作记录

读工作记录的 HTTP 接口用于整理候选资料，不等于把正文发布为项目记忆。

`GET /v2/projects/{project_id}/deliveries/{delivery_id}/work-note?delivery_digest={sha256}`

调用方用已取得的同一 Project、交付 ID 和交付摘要，不能省略摘要或用最新版替代。仅 owner 或当前 main 能读取；必须是 owner 已签收的执行交付，方案后来被替换也能读该历史来源。方案只授权 main 签收而没有 owner 签收的记录不在本接口范围内。

成功返回 `project_id`、`delivery_id`、`delivery_digest`、`run_id`、`note_id`、原样 UTF-8 `body` 和 `body_sha256`。控制端按原补交载荷摘要核对正文；数据损坏时报错，不返回笔记。未签收、外项目错配、摘要错误和没有正文时没有可读记录。纯读取不生成 Run、不扣 Worker 知识预算、不发布、不批准、不分享、不导入。返回的工作记录也不是获批的项目知识版本。

## MCP 与终端读取

本地 MCP 桥提供 `bean_get_accepted_work_note`，参数须同时给出 `project_id`、`delivery_id` 和 `delivery_digest`。三项选择器在本地按上述规则校验；未知或多出的字段、重复键、非法项目、交付编号或摘要会被直接拒绝，请求不会发往控制端。凭据沿用启动 `bean mcp` 时的 `BEAN_TOKEN`，owner 或当前 main 可读，其他身份仍由控制端拒绝。工具返回的 JSON 对象字段与上面的 HTTP 成功正文一致，不签收、不发布、不导入。

终端可用 `bean work-note accepted PROJECT DELIVERY SHA256` 读取同一份工作记录。命令按本地凭据向控制端请求，把已核对的原始 `body` 字节写入标准输出，不附加换行或 JSON 包装；失败不输出正文。它只读取明确给出的交付版本，旧凭据、其他项目、缺失或篡改的正文分别沿用控制端错误。owner 另可用 `bean qbase export-work-note` 将同一份已签收工作记录带溯源 frontmatter 安全导出到本地 `qbase` vault，见 [将 V2 已签收工作记录导出到 qbase](qbase-work-note-export.md)。

本地复验：`sh scripts/test-postgres.sh go test -race -count=1 -v ./cmd/bean -run '^TestRD03AcceptedWorkflowWorkNoteHTTP$'`。测试使用真实 Go HTTP、PostgreSQL、合成 Git 交付和 Device 票据，Harness 准入由固定夹具提供，不执行模型。
