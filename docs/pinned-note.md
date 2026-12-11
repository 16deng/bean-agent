# 按批准版本打开原笔记

在已配置 `BEAN_ADDR` 和 `BEAN_TOKEN` 的终端执行 `bean knowledge-open REV SHA256`。用 `bean show REV` 找到 `spec.knowledge_sha256`。它核对笔记字节，方案顶层摘要用于批准。

已获 owner 批准的笔记可以凭原方案版本和笔记摘要再次打开。标准输出保留原来的 UTF-8、BOM、换行和末尾字节。创建或批准后续版本会保留原批准的笔记。工作机、草稿、错误笔记摘要或缺少笔记时返回错误。

在临时 PostgreSQL 中复跑：

```sh
sh scripts/test-postgres.sh go test -race -count=1 -v -run '^TestOpenPinnedNotePostgres$' ./cmd/bean
```
