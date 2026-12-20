# 持续集成

GitHub Actions 在推送和 PR 更新时运行检查。工作流进入默认分支后，也可以从 Actions 页面手动运行。工作流使用只读仓库权限，不取模型密钥，不执行发布、合并或业务签收。触发条件见[工作流](../.github/workflows/ci.yml)与 [GitHub 事件说明](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows)。

在仓库根目录使用 Python 3.12 或更高版本和 Git 复核文档。建议在临时 Python 虚拟环境中运行以下命令。Markdown 解析器及其依赖的版本和 wheel 摘要固定在[依赖文件](requirements.txt)。

```sh
python -m pip install --only-binary=:all: --require-hashes -r ci/requirements.txt
python -m unittest discover -s ci -p 'test_*.py' -v
python ci/check_docs.py
bash ci/check_go.sh
```

文档检查读取 Git 跟踪的 Markdown。它按 CommonMark 并启用表格语法，核对解析出的相对链接和图片目标，包括带定义的引用式链接。行内代码、围栏、缩进代码和 HTML 注释中的示例不会触发链接检查。外网可达性、页内锚点、原始 HTML 属性和未定义的引用标签不在检查范围。

仓库要求代码围栏显式闭合，标为 JSON 的围栏须包含有效 JSON。`NaN` 和 `Infinity` 作为数字会被拒绝。示例包含 `after_sha256` 时，按 `after` 字符串的 UTF-8 字节重算摘要。自测在临时仓库内制造断链和错误样例，验证检查器会报错并返回非零退出码。

## Go 检查

当根目录有 `go.mod` 时，工作流按它指定的 Go 版本构建、执行 `go vet` 和测试。Ubuntu 运行 `bash ci/check_go.sh --postgres`，启动临时 PostgreSQL 实例供测试使用。macOS 仍运行 `bash ci/check_go.sh`，沿用 `go test -count=1 ./...`，不启动临时数据库，也不校验测试事件。缺少根目录的 `go.mod` 时，默认模式明确显示跳过并成功退出，`--postgres` 模式则报错并以非零状态退出。

PostgreSQL 模式运行一次 `go test -json -count=1 ./...`。即使测试命令成功退出，也必须在 `github.com/16deng/bean-agent/cmd/bean-server` 包里有一条 JSON 事件的 `Test` 精确等于 `TestV2WorkflowPostgresSentinel`，且 `Action` 为 `pass`。包级通过、子测试通过或日志中出现测试名都不能替代这条事件。目标测试被跳过或未找到这条通过事件时，校验失败。

缺少 PostgreSQL 服务端程序或临时实例初始化、启动失败属于环境准备错误。Go 构建或 `go vet` 失败会直接中止检查。Go 测试命令本身失败时保留其非零退出状态，不按事件缺失处理。

## 在 Linux 本地运行 PostgreSQL 检查

在仓库根目录以非 root 用户运行。需要 `go.mod` 指定版本的 Go、可通过 `python3` 调用的 Python 3，以及 PostgreSQL 服务端程序 `initdb`、`pg_ctl` 和 `postgres`。默认从 `PATH` 调用 `pg_config --bindir` 来定位这些程序。

```sh
bash ci/check_go.sh --postgres
```

如果没有 `pg_config`，或要选择另一套服务端程序，可以改用 `PG_BIN`。将示例路径替换为本机存放这些程序的目录。

```sh
PG_BIN=/usr/lib/postgresql/16/bin bash ci/check_go.sh --postgres
```

[临时 PostgreSQL 脚本](../scripts/test-postgres.sh) 创建独立的临时实例，只监听私有 Unix 套接字，不监听 TCP。脚本为测试命令设置指向该实例的 `BEAN_TEST_DATABASE_URL`，并在退出时负责停止实例和清理临时目录。这项检查不需要生产数据库或模型密钥。

## 可选模型场景

如需验证可选的模型场景，请在另行配置的环境中单独运行。托管机上的结果只覆盖被执行的检查，真实 Agent、自有设备、SSH 和产品签收另留证据。
