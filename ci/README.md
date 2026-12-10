# 持续集成

GitHub Actions 在推送和 PR 更新时运行检查，也可以从 Actions 页面手动运行。Ubuntu 和 macOS 使用相同的命令。工作流使用只读仓库权限，不取模型密钥，不执行发布、合并或业务签收。触发条件见[工作流](../.github/workflows/ci.yml)与 [GitHub 事件说明](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows)。

在仓库根目录使用 Python 3.12 或更高版本和 Git 即可复核文档。检查器使用 Python 标准库。

```sh
python -m unittest discover -s ci -p 'test_*.py' -v
python ci/check_docs.py
bash ci/check_go.sh
```

文档检查读取 Git 跟踪的 Markdown。它核对常用行内相对链接的文件或目录是否存在，解析标为 JSON 的代码块。示例包含 `after_sha256` 时，按 `after` 字符串的 UTF-8 字节重算摘要。当前不检查外网可达性、页内锚点和引用式链接。自测在临时仓库内制造断链和错误样例，验证检查器会报错并返回非零退出码。

当根目录有 `go.mod` 时，工作流按它指定的 Go 版本构建、执行 `go vet` 和测试。没有根模块时明确显示跳过。托管机上的结果只覆盖被执行的检查，真实 Agent、自有设备、SSH 和产品签收另留证据。
