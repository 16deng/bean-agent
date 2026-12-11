# 讨论决策的 Markdown 检查点

BeanAgent 在同一个事务中留存业务事件和其待写回的检查点。每次决策对应一份回执，重复请求沿用原决定和检查点。

- `approved` 记录 owner 批准时的方案版本、摘要、目标和指定签收人。可以在 Issue 和 Run 创建前写回。
- `review.changes_requested` 记录退回的 Issue、Run、Attempt、交付摘要及正式 Review 的理由和证据。返工后仍可追到原版本。
- `accepted` 记录指定签收人确认的精确交付版本。带版本的交付链接到项目文件。复用原文件路径的交付在检查点内保留签收时的完整报告。签收前仍须满足已有 Review 与必交文件要求。

配置了 `BEAN_PROJECT_ROOT` 的 `bean serve` 将检查点自动写入绑定项目的 `docs/aw/work/checkpoints/ledger/`。文件按补零的事件序号命名。写入端暂不可用时，已经满足条件的业务决定仍可生效，检查点留在数据库待写。使用同一项目根启动服务后，写入端会补写待处理的检查点。

用 `bean events` 找到决策对应的 `seq`。owner 和当前主会话可以按事件查回执和 `kind`，下面以事件 7 为例。[讨论事件](discussion-events.md)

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

已写入的回执反映写回时的文件，手工改动文件后原回执仍保留。首次在新版中提交的批准、正式退回和签收会进入写回队列。[AW 的目录与写回设计](references/aw-v1.3/aw-v1-architecture.md#74-已有目录映射与检查点写回)

升级会保留已有批准检查点和回执。更新期间，旧服务可以继续处理批准检查点，交付决策交给新版服务写回。

可用独立的 PostgreSQL 库复跑离线批准、版本 A 退回、版本 B 签收、补写、同名保护和权限用例。

```sh
sh scripts/test-postgres.sh go test -race -count=1 -v -run '^Test(ApprovalCheckpoint|DeliveryDecisionCheckpoints|OriginalReportCheckpoints)' ./cmd/bean
```
