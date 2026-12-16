# 本地 MCP 工具桥

`bean mcp` 使用标准输入和标准输出接收 MCP 消息。把它登记为本地 stdio 服务，可以让支持 MCP 的 CLI 在同一个 BeanAgent 控制端派工和查询结果。启动前由本机启动器设置 `BEAN_ADDR` 和当前主会话的 `BEAN_TOKEN`。凭据权限以控制端的当前记录为准。

**V2 知识选择器：** `bean_search_workflow_notes` 要求明确的 `project_id`，例：`{"project_id":"proj_fixture","query":"安装"}`。可省略 `query` 以列出第一页，翻页时给相同项目与检索词传上页的 `next_after` 作为 `after`。主客户端应只注入当前 main 凭据，控制端按已批准共享的版本搜索。服务端可对当前凭据可见的笔记正文做字面匹配；结果只有 alias、version、sha256 和可选分页游标。本工具不返回正文，也不提供单篇正文读取、发布或导入，不消耗 Worker 的分层读取配额。旧 `bean_knowledge_search` 不变。

```json
{
  "mcpServers": {
    "bean": {
      "command": "/absolute/path/to/bean",
      "args": ["mcp"]
    }
  }
}
```

`bean_get_plan` 只读核对确切的 V2 方案版本，例：`{"project_id":"proj_fixture","revision":2}`。回执包含冻结内容、摘要及该版本的状态（`draft`、`approved` 或 `superseded`）。缺少选择器或版本不存在时不取最新版。它不批准方案，也不派工。

如果客户端隔离了子进程环境，使用该客户端的环境变量传递功能或本机启动器注入这两个变量。把凭据保存在启动器的私有环境中。

### 起草 V2 方案

`bean_draft_plan` 接受确切的 `project_id` 和 `spec`。例如用当前绑定项目的初始或选定提交替换 `base_commit`，在指定项目起草文档变更：

```json
{
  "project_id": "proj_example",
  "spec": {
    "goal": "更新安装文档",
    "base_commit": "0123456789012345678901234567890123456789",
    "acceptor": "owner",
    "issues": [
      {"issue_key": "docs", "title": "补齐安装步骤", "role": "developer", "write_paths": ["docs/install.md"]}
    ]
  }
}
```

回执包含 `project_id`、`revision`、`digest`，状态为 `draft`。控制端按当前凭据授权；本地客户端应注入 main 凭据。起草不会审批、建立待办或启动 Run。owner 须通过可信入口单独核对并审批准确版本和摘要。若回执丢失，起草没有自动重试保证，请先核对该项目的现有方案，不盲目重发。

### 读取已签收交付的工作记录

`bean_get_accepted_work_note` 按 `project_id`、`delivery_id` 和 `delivery_digest` 读取 owner 已签收交付中的原始工作记录。三个选择器必须与完成回执一致，缺少摘要或只给交付编号都不会回退到最新版。仅 owner 或当前 main 凭据可读，其他凭据由控制端拒绝。它只返回 `project_id`、`delivery_id`、`delivery_digest`、`run_id`、`note_id`、`body` 和 `body_sha256`，不签收、不应用补丁、不发布或导入笔记；返回的工作记录也不是获批的项目知识版本。终端入口见 [工作记录读取](v2-accepted-work-note-read.md)。

### 原有工具

- `bean_delegate` 用获批计划的 `revision`、`sha256` 及本次调用的 `key` 创建 Run。丢失回复时，用相同的键和参数重试。返回的 `run_id` 可用于读取交付。
- `bean_inbox` 列出当前身份可见的原讨论 Run。
- `bean_get_run` 按 `run_id` 读取当前状态及可用交付。结果与 `bean delivery RUN` 使用同一个控制端入口。
- `bean_events` 分页读取原讨论的事件标识。首次传入字符串 `"0"` 作为 `after`，之后保存并原样使用上一页 `next_after`。游标、水位及事件序号都使用十进制字符串。`more_events` 为 `true` 时继续翻页。交付事件中的 `run_id` 可以传给 `bean_get_run`。事件页只含标识和类型。
- `bean_knowledge_search` 检索本项目可见笔记的版本回执。传入可选的 `query` 做字面匹配，翻页时用 `after` 传上一页的 `next_after`。当前主会话只会找到 owner 在获批方案中共享过的版本。符合任务笔记规则的版本可以用返回的回执显式选入任务。[项目知识用法](project-markdown.md#find-a-note)

### 读取指定的 V2 交付

`bean_get_delivery` 接受 `{"project_id":"proj_example","delivery_id":"delivery-example"}`。它按两个 ID 从控制端读取同一份已核验的原始补丁、检查证据与摘要，`current` 区分当前交付与历史交付。请求错误项目、失效凭据或损坏证据时返回错误，不会改读最新版本。运行 stdio 桥时使用当前 main 凭据；控制端仍负责身份判定。该工具不会签收、执行检查、应用补丁或向旧账本写入。

先从 BeanAgent 审批确切的计划版本，再让已接入的 CLI 派工。派工是异步的，结果由工作机会话完成后在原讨论读取。工作机执行和签收仍使用已有入口。

**V2 派工：** `bean_dispatch_issue` 用 `project_id`、`revision`、`digest`、`issue_key` 和 `idempotency_key`，在已获 owner 批准的确切方案中排队一个 Issue 的首次 Run。它不审批、不启动 Worker、不返工或签收；依赖尚未签收时不排队。返回的 V2 `run_id` 是字符串，不应传入旧的 `bean_get_run`。回执丢失时，用完全相同的参数和请求键重试，可以查回原排队回执；不要换一个键重试。

用 `sh scripts/test-postgres.sh go test -count=1 -run '^TestMCP' ./cmd/bean` 可验证 stdio 协商、工具列表、审批、身份、幂等重放和同一讨论读回。该测试使用真实 BeanAgent CLI、控制端和临时 PostgreSQL。不同厂商 CLI 和模型完成同一任务的实测另见 [V1 台账](https://github.com/16deng/bean-agent/issues/47)。

使用 `sh scripts/test-postgres.sh go test -count=1 -run '^(TestMCPWorkflowDeliveryRejectsInvalidSelectorsLocally|TestRD02WorkflowDeliveryHTTP)$' ./cmd/bean` 复跑 V2 的实际 stdio、控制端与 PostgreSQL 测试。交付为合成夹具，不调用编程模型。
