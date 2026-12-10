# 持续集成

GitHub Actions 在推送和 PR 更新时运行检查。工作流进入默认分支后，也可以从 Actions 页面手动运行。Ubuntu 和 macOS 使用相同的命令。工作流使用只读仓库权限，不取模型密钥，不执行发布、合并或业务签收。触发条件见[工作流](../.github/workflows/ci.yml)与 [GitHub 事件说明](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows)。

在仓库根目录使用 Python 3.12 或更高版本和 Git 复核文档。建议在临时 Python 虚拟环境中运行以下命令。Markdown 解析器及其依赖的版本和 wheel 摘要固定在[依赖文件](requirements.txt)。

```sh
python -m pip install --only-binary=:all: --require-hashes -r ci/requirements.txt
python -m unittest discover -s ci -p 'test_*.py' -v
python ci/check_docs.py
bash ci/check_go.sh
```

文档检查读取 Git 跟踪的 Markdown。它按 CommonMark 并启用表格语法，核对解析出的相对链接和图片目标，包括带定义的引用式链接。行内代码、围栏、缩进代码和 HTML 注释中的示例不会触发链接检查。外网可达性、页内锚点、原始 HTML 属性和未定义的引用标签不在检查范围。

仓库要求代码围栏显式闭合，标为 JSON 的围栏须包含有效 JSON。`NaN` 和 `Infinity` 作为数字会被拒绝。示例包含 `after_sha256` 时，按 `after` 字符串的 UTF-8 字节重算摘要。自测在临时仓库内制造断链和错误样例，验证检查器会报错并返回非零退出码。

当根目录有 `go.mod` 时，工作流按它指定的 Go 版本构建、执行 `go vet` 和测试。没有根模块时明确显示跳过。托管机上的结果只覆盖被执行的检查，真实 Agent、自有设备、SSH 和产品签收另留证据。
