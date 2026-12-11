# bean agent

[![CI](https://github.com/16deng/bean-agent/actions/workflows/ci.yml/badge.svg?branch=master)](https://github.com/16deng/bean-agent/actions/workflows/ci.yml)

bean agent 是面向个人的终端 Agent 工作台。你批准编程任务后，后台 Codex 在获准范围内改代码、跑测试，前台对话可以继续。完成后，在原讨论打开实际文件、核对测试，再签收对应的版本。

[快速试用](#快速试用) · [真实编程演示](#真实编程演示) · [文档](#文档)

![一次真实的 Codex 编程委托。后台会话启动后，主会话回复了另一问，随后打开并签收通过 Go 测试的源码。](docs/assets/codex-delegation.png)

图中事件来自同一次真实 Codex 运行，使用合成账本和工程测试身份。[原始运行记录](docs/evidence/ba-03-coding.json)

## 快速试用

用两个固定程序演示月报改名和签收，无需模型密钥。在 Linux 或 macOS 上以普通用户运行，Windows 可用 WSL。需要 Go 1.25 或以上版本和 PostgreSQL 服务端工具。

```sh
git clone https://github.com/16deng/bean-agent.git
cd bean-agent
mkdir -p out/evidence
BEAN_TEST_EVIDENCE_DIR="$PWD/out/evidence" \
  sh scripts/test-postgres.sh go test -count=1 -v -run '^TestTwoFixturePrograms$' ./cmd/bean
```

看到 `PASS` 后，打开日志中 `sanitized fixture evidence` 指向的目录。按 `receipt.json` 中的 `actual_path` 打开月报，首行应为「三月账本导出」。收据记录了签收人 `main` 和交付文件的 SHA-256。[单机交付复跑说明](docs/ba-02.md)

若 `pg_config` 不在 PATH，将 `PG_BIN` 指向同时包含 `initdb` 和 `pg_ctl` 的目录。

## 真实编程演示

样例任务修复账本的月份边界。执行会话先用 Go 测试复现失败，再修改 `ledger/range.go` 中获准的一个返回表达式。

```diff
- return day > start && day <= next
+ return day >= start && day < next
```

修复后，月初归入本月，次月首日归入下月。同一套测试中的 8 个具名用例和 891 组遍历输入均通过。

如果你已在 Linux 上登录 Codex CLI，准备好 Git、Go 和 PostgreSQL 服务端工具后，可以从仓库根目录运行试用脚本。[真实会话配置与复跑说明](docs/ba-03.md)

```sh
sh scripts/try-coding.sh
```

脚本先显示拟修改的文件、操作范围和方案摘要，输入 `APPROVE` 后才派工。当前可复跑的完整流程在单机账本样例上运行。[交付目标与验收边界](docs/delivery-goals.md)

## 文档

| 想做什么 | 入口 |
| --- | --- |
| 核对方案版本、允许修改的范围和签收人 | [批准方案](docs/ba-01.md) |
| 在原讨论找回待签文件 | [`bean desk` 与 `bean open`](docs/pending-desk.md) |
| 重试派工或补交已测过的代码 | [派工重试](docs/ba-04.md) · [结果补交](docs/ba-05.md) |
| 在本机进程间交接本次执行的源码和测试 | [编程输入交接](docs/ba-07-inputs.md) |
| 在 Linux 上导出已签收文件和摘要清单 | [ZIP 导出](docs/issue-export.md) |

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
