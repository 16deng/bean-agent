# 编程任务的知识版本

## K-01 批准一份确定的笔记

创建账本编程方案时，可以把一份 UTF-8 笔记明确选入。示例由本机操作者选择输入文件；服务不会按客户端传来的路径读取项目。

```sh
bean draft-code main --knowledge-stdin < march-rule.md
bean show 1
```

核对方案里的 `knowledge_text`、`knowledge_sha256` 和签收人后，owner 用方案的 `sha256` 运行 `bean approve 1 SHA256`。笔记摘要与方案摘要用途不同。修改本地笔记或创建第二个草稿不会更改已批准版本。省略选项时，既有方案的摘要及行为保持不变。单份笔记最多 8192 个 UTF-8 字节。

本项移植云端 `72271b3` 的 `freezeKnowledge` 所用的明确选择和版本冻结规则，使用主线方案与 PostgreSQL。该版本先开放拟稿、查看和批准，含笔记的执行请求会被拒绝。可用 `sh scripts/test-postgres.sh go test -count=1 -run '^TestApprovedKnowledgeIsAnExactSnapshot$' ./cmd/bean` 在临时数据库复跑。
