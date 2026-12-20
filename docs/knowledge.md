# 编程任务的知识版本

## K-01 批准一份确定的笔记

已保存为项目 Markdown 的规则或协作指引可以直接按名字、版本和摘要选入编程方案。首次共享由项目所有者选择。原讨论和工作机领取回执均可核对来源。[选择项目笔记版本](project-markdown.md#use-a-saved-version-in-a-coding-task)

创建账本编程方案时，可以把一份 UTF-8 笔记明确选入。示例由本机操作者选择输入文件；服务不会按客户端传来的路径读取项目。

```sh
bean draft-code main --knowledge-stdin < march-rule.md
bean show 1
```

核对方案里的 `knowledge_text`、`knowledge_sha256` 和签收人后，owner 用方案的 `sha256` 运行 `bean approve 1 SHA256`。笔记摘要与方案摘要用途不同。修改本地笔记或创建第二个草稿不会更改已批准版本。省略选项时，既有方案的摘要及行为保持不变。单份笔记最多 8192 个 UTF-8 字节。

本项移植云端 `72271b3` 的 `freezeKnowledge` 所用的明确选择和版本冻结规则，使用主线方案与 PostgreSQL。可用 `sh scripts/test-postgres.sh go test -count=1 -run '^TestApprovedKnowledgeIsAnExactSnapshot$' ./cmd/bean` 在临时数据库复跑。

## K-02 让正在执行的工作机会话查阅笔记

批准带笔记的方案后，照常运行 `bean live-code REV PLAN_SHA256`。领取时只交给工作机笔记摘要。只有当前已开工的尝试可以用只读工具 `bean_read_knowledge` 读取该 Run 获准的版本。控制端核对批准和身份，工作机核对回执及实际字节。更改原笔记或拟新草稿不会更换旧任务的知识；批准取代原授权的新方案后，旧尝试也不能再取原笔记。知识文本不增加工具权限。

使用临时 PostgreSQL 运行 `sh scripts/test-postgres.sh go test -v -count=1 -run '^TestOnlyRunningAttemptReadsPinnedKnowledge$' ./cmd/bean`。在已有本机 Linux Codex 环境中，可用 `BEAN_TEST_KNOWLEDGE=1 BEAN_TEST_LIVE_CODING=1 sh scripts/test-postgres.sh go test -v -count=1 -run '^TestRealCodingTrial$' ./cmd/bean` 验证真实执行者按已选摘要查阅规则、运行 Go 红绿测试，再由测试主会话核对并签收。

## K-03 按层取获准的字节

工作机可向 `GET /v1/runs/{run}/attempts/{attempt}/knowledge/{hash}/layers/{level}?max_bytes=N` 请求标题、概要或全文。`title` 为首个非空行，`summary` 为标题后的第一个非空段落，`full` 为完整笔记。支持 LF、CRLF、单独 CR 以及 Unicode 行和段分隔符，返回的内容保留原换行符。文件开头只有 UTF-8 BOM 和空白的行会跳过，BOM 与标题在同一行时保留原字节。回执包含知识摘要、层名、这一层的 SHA-256 和实际 UTF-8 字节数。概要缺失时返回未找到。若整层不能放入本次字节上限，返回 `knowledge_budget_exceeded`，不会截断或改发全文。

[分层读取测试](../cmd/bean-server/knowledge_layer_test.go)覆盖中文、CRLF、多行概要、缺失层、边界字节和错误尝试。

## K-04 限制编程会话实际读入的知识

启动器可设置 `BEAN_KNOWLEDGE_BUDGET_BYTES`，范围为 0 到 8192，默认 8192。例如 `BEAN_KNOWLEDGE_BUDGET_BYTES=128 bean live-code REV PLAN_SHA256`。这个上限只统计本次后台模型会话通过工具成功读取的笔记 UTF-8 字节。重复读取也会计数。拒绝、回执出错或读取不存在的层不会扣减余额。设为 0 时不会交给模型任何笔记内容。

主会话看到批准摘要。启动器提示工作会话优先请求概要，需要时可请求标题或全文。是否实际查阅以及读了哪一层，可在读取事件中核对。启动器把收到的每一层与已批准笔记对应部分的摘要核对，超出余额时不交付部分文本。事件记录层名、原笔记摘要、该层摘要和字节数。此上限不统计源码、聊天和工具回执的包装，不跨启动累计，也不限制 owner 核对原件。

运行 `go test -race -run 'TestWorkerKnowledgeBudget|TestPrepareKnowledge' ./internal/live` 可检验伪造层及同时重复读取。上文的 `TestRealCodingTrial` 在启用知识夹具时会设置小于全文的预算，并核对实际工作会话读入的概要、Go 测试与签收版本。
