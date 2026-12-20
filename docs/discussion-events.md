# 从上次的位置读取原讨论的进度

在已经配置 `BEAN_ADDR` 和 `BEAN_TOKEN` 的终端运行 `bean events`。主会话和 owner 都能读取，工作机不能读取。事件只包含序号、类型和适用的方案版本或 Run 编号。列表不带评论正文、模型输入或文件内容。了解某个 Run 的当前交付情况，请用 `bean delivery RUN`。

本页的 `next_after` 是最后一条已读事件的序号。保存这个数字，下次把它传给 `bean events` 就能续读。以下命令从第 64 条之后继续读取。

```sh
bean events 64
```

每次最多返回 64 条。若 `more_events` 为真，使用刚收到的 `next_after` 再取一页。`watermark` 是读取这一页时讨论中最后一条已提交事件的序号。读到末尾后可以保留游标，稍后查看新事件。空页返回空数组并保持游标。控制端重启后同一数据库中的游标继续有效。游标超过当前数据库的进度时，命令会报告错误。

## 写入顺序与旧数据

迁移在原事件表中为已有记录保留其编号作为历史游标，历史编号可能有间隔。之后每次插入都在写事件的同一数据库事务中分配讨论序号。未提交的写入不会推进读者看到的进度，回滚也不会消耗讨论序号。旧版 BeanAgent 继续使用原来的插入语句时也会经过同一触发器。并行读取的每一页使用自己的只读快照。

## AW 来源与验证

移植基于 AW 分支 `goal/v1-delivery` 的提交 `72271b32d11c82ec3aabca91cec36204a8fe7444`。AW 的 `internal/store/postgres/store.go` 在事件事务中递增讨论序号，`internal/store/postgres/main_packet.go` 的 `MainPacket` 在只读快照中读取最多 64 条元数据，再计算下一页游标。BeanAgent 复用了这段分页读取逻辑，用自己的 ledger 讨论、权限和方案版本字段接入。独立的时钟行和数据库触发器用于兼容只认识旧字段的写入端。本次不包含 AW 的主会话换任、设备传输或知识权限。

从仓库根目录可用以下命令在临时 PostgreSQL 中复验。[并发写入测试](../cmd/bean-server/event_order_test.go)实际等待后一笔事务被前一笔阻塞，[终端续读测试](../cmd/bean-server/events_cli_test.go)覆盖跨页、重启和空页，[升级测试](../cmd/bean-server/event_upgrade_test.go)覆盖旧记录和旧写入语句。

```sh
sh scripts/test-postgres.sh go test -race -count=1 -run '^(TestDiscussionEventCommitOrder|TestDiscussionEventsCLIResumesAfterRestart|TestEventCursorUpgradeFrom001|TestLedgerEventAPI|TestEvents|TestEventsRejectsNegativeCursor)$' ./cmd/bean ./internal/client
```
