# WORKSPACE-AGY-MAIN-01 用 Antigravity 担任主 Agent

`bean-antigravity-main` 是 `bean workspace` 的 `kind: command` 主协调者适配器。它处理主 Agent 的 `discussion`（讨论）、`planning`（拟定多任务方案）和 `summary`（汇总已审查交付）三类请求，通过 Antigravity CLI 的无头协议开启独立会话，并在复核会话编号与响应格式后交回 Workspace。[Antigravity 无头协议](https://antigravity.google/docs/cli/headless/)

使用含有 `bean workspace` 功能的 BeanAgent，并准备操作者已登录的 Antigravity CLI。适配器和 Workspace 可以分别构建。

```sh
go build -o /absolute/path/to/bean-antigravity-main ./cmd/bean-antigravity-main
```

WSL 工作台使用 Windows 版 `agy.exe` 时，从 WSL 构建 Windows 版适配器，以 `/mnt/c/.../bean-antigravity-main.exe` 配置 `command`，并在 `args` 中传入 `--agy` 和 Windows 绝对路径，例如 `"C:\\Tools\\agy.exe"`。适配器在 Windows 上启动 CLI，让工作目录、设置和日志使用本机路径。

```sh
GOOS=windows GOARCH=amd64 go build -o /mnt/c/Tools/bean-antigravity-main.exe ./cmd/bean-antigravity-main
```

将以下条目并入 Workspace 配置，再用该配置运行 `bean workspace init`。`main` 指向 Antigravity，下游开发和审查可继续由 Codex、Claude Code 或其他 `kind: command` 适配器承担。若使用 `model_flag`，可将 `models_argv` 指向 `agy models`，通过 `bean workspace models antigravity` 与 `bean workspace use-model antigravity MODEL_ID` 查询并切换模型。

```json
{
  "main": "antigravity",
  "reviewer": "reviewer",
  "agents": {
    "antigravity": {
      "kind": "command",
      "command": "/absolute/path/to/bean-antigravity-main",
      "args": ["--agy", "/absolute/path/to/agy"],
      "model_flag": "--model",
      "models_argv": ["/absolute/path/to/agy", "models"]
    },
    "builder": {"kind": "codex"},
    "reviewer": {"kind": "claude"}
  }
}
```

对于已初始化的工作台，也可以单独登记并切换主 Agent：

```sh
bean workspace set-agent antigravity ./antigravity-main.json
bean workspace use-main antigravity
```

每次调用从独立的空目录启动，以 `plan` 模式配合临时拒绝规则限制文件、终端、网页和 MCP 工具。适配器拒绝 `review` 和 `development` 请求，也不会透传未校验的字段。调用成功时，标准输出只有 `session` 和 `text`。请求和回执各限 2 MiB，`discussion` 与 `summary` 正文限 32,768 字节。与所有 `kind: command` 适配器一致，讨论回复以整段返回，不提供原生流式增量。方案批准与最终交付签收仍由项目所有者在工作台完成。[Antigravity 权限规则](https://antigravity.google/docs/permissions/?tab=cli)

用固定 CLI 进程复跑三类主角色请求、参数、权限隔离、响应校验及异常路径。

```sh
go test -count=1 -v ./cmd/bean-antigravity-main
```
