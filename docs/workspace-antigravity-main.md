# WORKSPACE-AGY-MAIN-01 用 Antigravity 担任工作台主 Agent

`bean-antigravity-main` 是 `bean workspace` 的 `kind: command` 主 Agent 适配器。它仅接收工作台的 `discussion`、`planning` 和 `summary` 请求，通过 Antigravity CLI 的标准输入开启独立会话，复核会话编号与响应格式后，将答复交回 Workspace。[Antigravity 无头协议](https://antigravity.google/docs/cli/headless/)

使用含有 `bean workspace` 功能的 BeanAgent，并准备操作者已登录的 Antigravity CLI。适配器和 Workspace 可以分别构建。

```sh
go build -o /absolute/path/to/bean-antigravity-main ./cmd/bean-antigravity-main
```

WSL 工作台使用 Windows 版 `agy.exe` 时，从 WSL 构建 Windows 版适配器，以 `/mnt/c/.../bean-antigravity-main.exe` 配置 `command`，并在 `args` 中传入 `--agy` 和 Windows 绝对路径，例如 `"C:\\Tools\\agy.exe"`。适配器在 Windows 上启动 CLI，让工作目录、设置和日志使用本机路径。

```sh
GOOS=windows GOARCH=amd64 go build -o /mnt/c/Tools/bean-antigravity-main.exe ./cmd/bean-antigravity-main
```

将以下条目并入 Workspace 配置，再用该配置运行 `bean workspace init` 或 `bean workspace set-agent`。`command` 指向适配器，`args` 的 `--agy` 指向操作者信任的 Antigravity CLI 可执行文件。可在配置中通过 `model_flag` 与 `models_argv` 查询并切换模型，或在 `args` 末尾追加 `"--model", "MODEL_SLUG"`。

```json
{
  "main": "antigravity",
  "agents": {
    "antigravity": {
      "kind": "command",
      "command": "/absolute/path/to/bean-antigravity-main",
      "args": ["--agy", "/absolute/path/to/agy"],
      "model_flag": "--model",
      "models_argv": ["/absolute/path/to/agy", "models"]
    }
  }
}
```

每次调用从独立的空目录启动，以 `plan` 模式配合临时拒绝规则限制文件、终端、网页和 MCP 工具。适配器明确拒绝 `development` 和 `review` 请求；`planning` 请求只接受合法的方案 JSON；`discussion` 与 `summary` 回复限制在 32,768 字节以内。调用成功时，标准输出只有 `session` 和 `text`。请求和回执各限 2 MiB。方案批准与最终交付签收仍由项目所有者在工作台完成。[Antigravity 权限规则](https://antigravity.google/docs/permissions/?tab=cli)

用固定 CLI 进程复跑参数、标准输入、三类主角色回包及异常路径。

```sh
go test -count=1 -v ./cmd/bean-antigravity-main
```
