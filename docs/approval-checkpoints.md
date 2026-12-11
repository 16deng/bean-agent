# 批准方案的 Markdown 检查点

owner 成功批准方案时，BeanAgent 在同一数据库事务中留存批准事件与待写回的检查点。正文记录当时的讨论事件、方案版本、SHA-256、目标和指定签收人。可以在 Issue 和 Run 创建前写回。每个新批准的事件对应一个回执，重复提交相同批准会拿到原批准。

配置了 `BEAN_PROJECT_ROOT` 的 `bean serve` 将检查点自动写入绑定项目的 `docs/aw/work/checkpoints/ledger/`。文件按补零的事件序号命名。项目写入端离线时，批准仍可生效，写回任务留在数据库中。使用同一项目根启动服务后，写入端会补写待处理的检查点。

用 `bean events` 找到 `approved` 事件的 `seq`。owner 和当前主会话可以按事件查回执，下面以事件 7 为例。[讨论事件](discussion-events.md)

```sh
bean checkpoint show 7
```

- `pending` 表示等待写回。若回执包含 `write_unavailable`，请检查项目目录，服务会继续重试。
- `written` 附上已写入的项目相对路径和当时的 SHA-256。相同文件已存在时，写入端可补回执。
- `conflict` 与 `file_conflict` 表示原名称和带摘要的备用名称均已有不同内容。两份手稿都会保留。若只有原名称被占用，写入端会自动使用 `<事件序号>-aw-<SHA-256>.md`。

owner 可以将其中一份手稿移到自己的保留路径，再用原事件重新排队。重试沿用原先保存的版本和摘要。

```sh
bean checkpoint retry 7
```

检查点回执与数据库里的批准各自记录。已写入的回执反映当时的文件；手工改动文件后，原回执仍保留。升级后首次批准的方案会进入写回队列。按 [AW 的目录与写回设计](references/aw-v1.3/aw-v1-architecture.md#74-已有目录映射与检查点写回) 移植了默认绑定目录中的批准事件。

可用独立的 PostgreSQL 库复跑离线批准、自动补写、同名保护和权限用例。

```sh
sh scripts/test-postgres.sh go test -race -count=1 -v -run '^TestApprovalCheckpoint' ./cmd/bean
```
