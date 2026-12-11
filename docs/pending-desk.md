# 在原讨论找回待签交付

重新打开已配置 `BEAN_ADDR` 和 `BEAN_TOKEN` 的终端，运行 `bean desk`。对于当前获批方案，它列出由当前身份签收、已登记交付路径的待核对文件。每项含 Issue、Run、方案版本、候选摘要与项目内路径。切换批准版本后列表随当前方案更新，签收后该项从待办中移除。

用条目中的 Run 号运行 `bean open RUN` 可重新打开经摘要核对的文件。列表只读；文件的实际可打开性在打开时核对。工作机身份访问此视图会被拒绝。

来源为冻结 AW 的 `internal/domain/desk.go`、`internal/store/postgres/desk.go` 和 `tests/e2e/desk.py` 的待签责任视图。可在临时 PostgreSQL 复跑对应验收。

```sh
sh scripts/test-postgres.sh go test -race -count=1 -run TestDeskPending -v ./cmd/bean
```
