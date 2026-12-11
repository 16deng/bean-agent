# WORKSPACE-CODEBUDDY-01 使用 CodeBuddy 开发 Worker

以 `kind: "command"` 将 `bean-codebuddy-worker` 登记到 `bean workspace` 的 Agent 列表。批准方案时，把对应开发任务的 `agent` 设为 `codebuddy`，并核对同一任务的 `write` 路径、选入文件和检查。主 Agent 和审查 Agent 使用工作台原有配置。

先在运行 CodeBuddy 的系统完成正常登录，然后构建适配器。Linux 示例。

```sh
go build -o /path/to/bean-codebuddy-worker ./cmd/bean-codebuddy-worker
```

以下是可放入 `agents` 的条目。`--model` 和 `--effort` 由操作者按已配置的 CodeBuddy 模型选填。

```json
{
  "codebuddy": {
    "kind": "command",
    "command": "/path/to/bean-codebuddy-worker",
    "args": ["--cli", "/path/to/codebuddy", "--effort", "high"]
  }
}
```

Windows npm 安装可使用 Windows 构建的适配器。将 `--cli` 指向 `node.exe`，并用 `--entry` 指向安装包中的 `bin/codebuddy` JavaScript 入口，两者都使用绝对路径。通过 WSL 启动 Windows 适配器时，工作台的 `command` 使用可执行文件的 WSL 路径，适配器的 `--cli` 和 `--entry` 使用 Windows 路径。

适配器仅接受 `development` 请求，把获批任务、选入文件及返工上下文由 stdin 交给 CodeBuddy。每次启动使用独立空目录、空工具集与严格的空 MCP 配置。使用 `--setting-sources none` 关闭用户、项目及本地设置来源。工作模式为单轮，禁用 hooks、后台任务和会话持久化。子进程可沿用 CodeBuddy 原有登录环境，支持已设置的 `CODEBUDDY_API_KEY` 或 `CODEBUDDY_AUTH_TOKEN`。[CodeBuddy 非交互模式](https://www.codebuddy.ai/docs/cli/headless) · [参数参考](https://www.codebuddy.ai/docs/cli/cli-reference) · [认证环境变量](https://www.codebuddy.ai/docs/cli/env-vars)

CodeBuddy 原生返回完整成功结果之后，适配器输出一行 `{"session":"…","text":"…"}`。工作台继续核对候选文件范围和交付检查。身份、权限、原生响应或进程失败时，可以在工作台查看对应任务的核对状态。

```sh
go test -race -count=1 -v ./cmd/bean-codebuddy-worker
```
