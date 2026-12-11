# bean agent

[![CI](https://github.com/16deng/bean-agent/actions/workflows/ci.yml/badge.svg?branch=master)](https://github.com/16deng/bean-agent/actions/workflows/ci.yml)

bean agent 是面向个人的终端 Agent 工作台。批准一项任务后，你可以在前台继续聊天，由主会话把工作派给后台。完成后，在原讨论打开实际文件、核对测试，并签收对应版本。

[快速试用](#快速试用) · [真实编程演示](#真实编程演示) · [开发](#开发)

## 快速试用

先跑一次报告交付。一个固定程序把月报标题改为「三月账本导出」，另一个读回落盘的报告并签收。需要 Go 1.25 或以上版本和 PostgreSQL 服务端工具。在 Linux 或 macOS 上以普通用户运行，Windows 可用 WSL。这个示例无需模型密钥。

```sh
git clone https://github.com/16deng/bean-agent.git
cd bean-agent
mkdir -p out/evidence
BEAN_TEST_EVIDENCE_DIR="$PWD/out/evidence" \
  sh scripts/test-postgres.sh go test -count=1 -v -run '^TestTwoFixturePrograms$' ./cmd/bean
```

看到 `PASS` 后，在日志中找到 `sanitized fixture evidence` 指向的目录。打开其中的 `receipt.json`，再按收据中的 `actual_path` 打开交付的月报。收据也记录了文件的 SHA-256 和签收人。临时数据库会在测试退出时清理。[单机交付复跑说明](docs/ba-02.md)

若 `pg_config` 不在 PATH，将 `PG_BIN` 指向同时包含 `initdb` 和 `pg_ctl` 的目录。

## 真实编程演示

两个独立的 Codex 会话修复了一个账本筛选错误。主会话派工后继续回答问题。后台先用 Go 测试复现失败，再修改获准的 `ledger/range.go` 并重跑相同的用例。

```diff
- return day > start && day <= next
+ return day >= start && day < next
```

这次修复通过了 8 个具名用例和 891 组遍历输入。原讨论里可以打开修复后的源码、改前和改后的测试报告以及签收摘要。[真实运行记录](docs/evidence/ba-03-coding.json)

亲自试用时，在已登录 Linux Codex CLI 且安装了 Git 的环境中，从仓库根目录运行下列命令。脚本会先展示允许修改的范围和方案摘要，待你输入 `APPROVE` 后派工。[真实会话配置与复跑说明](docs/ba-03.md)

```sh
sh scripts/try-coding.sh
```

## 一次委托

```mermaid
flowchart LR
    owner["本人批准版本"] --> lead["主会话派工"]
    lead --> worker["后台执行与测试"]
    worker --> delivery["原讨论打开并签收文件"]
```

批准绑定方案版本、允许修改的范围和签收人。工作完成后，`bean desk` 可以列出当前身份待签的交付，`bean open RUN` 打开指定执行的实际文件。签收时服务会重新核对落盘文件的 SHA-256。[批准规则](docs/ba-01.md) · [待签工作台](docs/pending-desk.md)

目前的完整试用在单机账本样例上进行。真实编程演示把修改范围限定在一个 Go 函数的返回表达式。[交付目标与验收边界](docs/delivery-goals.md)

## 更多使用场景

- 用同一请求重试派工，或在断线后补交已测过的代码。[派工重试](docs/ba-04.md) · [结果补交](docs/ba-05.md)
- 在本机进程间交接本次执行选定的源码和测试。[编程输入交接](docs/ba-07-inputs.md)
- 在 Linux 上把已签收文件和摘要清单导出为 ZIP。[导出交付](docs/issue-export.md)

## 开发

在仓库根目录编译 CLI，并通过临时 PostgreSQL 运行测试。

```sh
go build -o ./bean ./cmd/bean
sh scripts/test-postgres.sh go test -count=1 -v ./...
```

[开发规范](AGENTS.md) · [持续集成](ci/README.md)

<details>
<summary>aw v1.3 设计参考</summary>

- [产品需求](docs/references/aw-v1.3/aw-v1-product.md)
- [技术架构](docs/references/aw-v1.3/aw-v1-architecture.md)
- [实施与验证](docs/references/aw-v1.3/aw-v1-development.md)
- [开发规范](docs/references/aw-v1.3/aw-v1-development-standards.md)
- [软件设计说明书](docs/references/aw-v1.3/aw-v1-sdd.md)

</details>
