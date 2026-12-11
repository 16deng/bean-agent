# 打开原讨论的最近评论

在配置 owner 或 main 身份的终端运行 `bean comments`。两种身份都能读取当前讨论最近 50 条评论。响应返回讨论编号，每条评论带有原事件编号、作者和正文，按事件编号从新到旧排列。正文保留换行、空白与 @ 提及。工作机身份访问时返回权限错误。

用 `bean comment` 继续记录讨论。评论与 @ 提及只写入讨论记录。既有状态命令与讨论事件流继续提供计数和事件元数据。

可在临时 PostgreSQL 中复跑回归测试。用例核对最近 50 条、正文原样读回、控制端重启与工作机权限。

```sh
sh scripts/test-postgres.sh go test -race -count=1 -v -run '^TestCommentFeed$' ./cmd/bean
```
