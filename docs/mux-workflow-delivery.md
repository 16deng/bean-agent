# 在终端查看和签收指定交付

Linux 上的 `bean mux` 可从绑定仓库读取控制端的指定方案和交付。需要已经完成的 `bean init`、与项目绑定一致的本机控制地址和当前操作者凭据。终端里的 Worker 无需接收这些凭据。

## 查看

以下示例假定方案版本和交付 ID 已从派工与交付回执中取得。

```sh
bean mux --plan-revision "$revision"
bean mux --plan-revision "$revision" --delivery-id "$delivery"
```

第一条命令列出当期获批方案的任务。第二条显示指定版本的摘要、基线、检查结果、原始补丁及签收时间。标记为 `archived` 的交付只可查阅。两条命令均不会签收、创建分支或启动 Worker。

## 签收一份没有上游依赖的交付

```sh
bean mux --plan-revision "$revision" --delivery-id "$delivery" --accept
```

1. 核对项目、方案、Issue、Run、尝试号和交付摘要。核对带竖线前缀的证据及补丁。控制符、反斜杠及确认提示中的保留文本会转义。预检在隔离的 Git 仓库对照冻结基线和获批写入范围进行。
2. 看到最后的确认提示后，在同一个终端输入整行 `ACCEPT`。直接回车取消。控制端再次核对版本、权限和所需审查。只有 owner 或方案明确指定的 main 可以签收。
3. 看到 `Acceptance confirmed` 后查看签收人和时间。收到匹配的控制端回执后，本地才会保存交付。Git 从冻结基线创建 `bean/workflow/<摘要>` 分支，保留当前分支、索引和未提交修改。补丁没有变化时跳过建分支。可用 `git show` 加输出的分支名核对改动。

## 中断与重试

- 若回执不确定，请先去掉 `--accept`，用原方案版本和交付 ID 只读核对。客户端不会自动重发请求或改签新的交付。
- 若已确认签收，但出现 `Local save unconfirmed`，先核对 Git 绑定、同名分支及文件权限。保留已有分支。恢复后可对仍然有效的同一交付再次明确确认，取回原签收时间和同一 Git 提交。已有同名分支指向不同提交时会停止。
- 本入口依赖 Linux 的 `/usr/bin/git` 和 `/proc/self/fd`。它只签收当前选中的一份交付。带上游依赖的补丁、方案组合验收、主对话消息和下游派工均由各自流程处理。

运行 `sh scripts/test-postgres.sh go test -count=1 -v ./cmd/bean -run '^TestMux(ControlView|WorkflowAccept)'` 可复测。测试使用合成项目、固定的 Device 准入和 Git 编辑、真实 Linux PTY、本地控制端与 PostgreSQL。
