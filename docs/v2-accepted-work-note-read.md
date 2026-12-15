# 读取 owner 已签收交付的精确工作记录

读工作记录的 HTTP 接口用于整理候选资料，不等于把正文发布为项目记忆。

`GET /v2/projects/{project_id}/deliveries/{delivery_id}/work-note?delivery_digest={sha256}`

调用方用已取得的同一 Project、交付 ID 和交付摘要，不能省略摘要或用最新版替代。仅 owner 或当前 main 能读取；必须是 owner 已签收的执行交付，方案后来被替换也能读该历史来源。方案只授权 main 签收而没有 owner 签收的记录不在本接口范围内。

成功返回 `project_id`、`delivery_id`、`delivery_digest`、`run_id`、`note_id`、原样 UTF-8 `body` 和 `body_sha256`。控制端按原补交载荷摘要核对正文；数据损坏时报错，不返回笔记。未签收、外项目错配、摘要错误和没有正文时没有可读记录。纯读取不生成 Run、不扣 Worker 知识预算、不发布、不批准、不分享、不导入。此接口尚未接入 MCP 或终端，返回的工作记录也不是获批的项目知识版本。

本地复验：`sh scripts/test-postgres.sh go test -race -count=1 -v ./cmd/bean -run '^TestRD03AcceptedWorkflowWorkNoteHTTP$'`。测试使用真实 Go HTTP、PostgreSQL、合成 Git 交付和 Device 票据，Harness 准入由固定夹具提供，不执行模型。
