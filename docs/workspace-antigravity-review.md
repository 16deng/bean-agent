# WORKSPACE-AGY-REVIEW-01 用 Antigravity 审查候选

`bean-antigravity-review` 是 `bean workspace` 的 `kind: command` 审查适配器。它接收一份包含候选摘要、补丁、任务和测试记录的请求，通过 Antigravity CLI 的标准输入开启独立会话。适配器复核会话编号和模型回传的候选摘要，再把审查结论交回 Workspace。[Antigravity 无头协议](https://antigravity.google/docs/cli/headless/)

使用含有 `bean workspace` 功能的 BeanAgent，并准备操作者已登录的 Antigravity CLI。Windows 版 `agy` 1.5.27 通过单次 JSON 冒烟测试，1.5.28 通过流式交互和读取拒绝探针。适配器和 Workspace 可以分别构建。

```sh
go build -o /absolute/path/to/bean-antigravity-review ./cmd/bean-antigravity-review
```

WSL 工作台使用 Windows 版 `agy.exe` 时，从 WSL 构建 Windows 版适配器，以 `/mnt/c/.../bean-antigravity-review.exe` 配置 `command`，并在 `args` 中传入 `--agy` 和 Windows 绝对路径，例如 `"C:\\Tools\\agy.exe"`。适配器在 Windows 上启动 CLI，让工作目录、设置和日志使用本机路径。

```sh
GOOS=windows GOARCH=amd64 go build -o /mnt/c/Tools/bean-antigravity-review.exe ./cmd/bean-antigravity-review
```

将以下条目并入 Workspace 配置，再用该配置运行 `bean workspace init`。`command` 指向适配器，`args` 的 `--agy` 指向操作者信任的 Antigravity CLI 可执行文件。可在 `args` 末尾追加 `"--model", "MODEL_SLUG"`，模型名称从所装 CLI 的 `agy models` 查询。

```json
{
  "reviewer": "antigravity",
  "agents": {
    "antigravity": {
      "kind": "command",
      "command": "/absolute/path/to/bean-antigravity-review",
      "args": ["--agy", "/absolute/path/to/agy"]
    }
  }
}
```

每次调用从独立的空目录启动，以 `plan` 模式配合临时拒绝规则限制文件、终端、网页和 MCP 工具。调用成功时，标准输出只有 `session` 和 `text`。请求和回执各限 2 MiB。Workspace 记录的是候选审查，项目签收仍由该工作台的指定签收人完成。[Antigravity 权限规则](https://antigravity.google/docs/permissions/?tab=cli)

用固定 CLI 进程复跑参数、标准输入、回包及异常路径。

```sh
go test -count=1 -v ./cmd/bean-antigravity-review
```
