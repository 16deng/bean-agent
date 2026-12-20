<div align="center">

<picture>
  <source media="(prefers-reduced-motion: reduce)" srcset="docs/assets/bean-agent-hero.png">
  <img alt="bean agent" src="docs/assets/bean-agent-hero.gif" width="896">
</picture>

**给个人开发者的终端 Agent 工作台。**

批准方案后，把编程任务交给后台 Codex，前台对话可以继续。做完后，在原讨论打开实际文件、核对测试，再签收对应版本。

在已有提交的 Git 项目中完成 Agent 配置和初始化后，直接运行 `bean` 即可打开项目讨论。关联 worktree 也可接回同一段讨论。 [Git 项目工作台](docs/workspace.md)

[开始使用](#开始使用) · [任务交接](#把任务交给后台) · [真实编程演示](#真实编程演示) · [文档](#文档)

[![CI](https://github.com/16deng/bean-agent/actions/workflows/ci.yml/badge.svg?branch=master)](https://github.com/16deng/bean-agent/actions/workflows/ci.yml)

</div>

![真实 Codex 运行记录。后台启动后，主会话继续答复，随后打开并签收通过 Go 测试的源码。](docs/assets/codex-delegation.png)

图中是两个真实 Codex 会话在合成账本上的一次运行。方案由工程测试身份批准。[原始运行记录](docs/evidence/ba-03-coding.json)

---

## 什么是 bean agent？

在一个终端里和 Agent 讨论清楚需求，再切到另一个会话转述任务、等测试跑完、把结果贴回来，容易丢掉批准时的上下文。bean agent 把方案、执行、交付文件和签收记录留在原讨论里。适合能说清改动范围、希望交给后台处理的小型编程任务。

## 把任务交给后台

先和主会话约定目标、允许修改的文件和签收人。批准绑定方案版本与摘要。随后主会话负责派工，独立的执行会话收到获准的源码和测试。它在后台工作时，主会话仍能回答你的问题。[批准方案](docs/ba-01.md) · [编程输入交接](docs/ba-07-inputs.md)

## 回到原讨论验收

用 `bean desk` 找回待签文件，用 `bean open RUN` 打开对应的交付。签收时系统核对实际落盘文件的 SHA-256。[待签工作台](docs/pending-desk.md)

编程方案可要求方案所有者审查。对应版本通过审查并写回后，主会话才可签收。对已写回的退回版本发起返工时，系统会创建新的执行记录，保留原版本和退回理由。[版本审查与返工](docs/ba-09-review.md)

## 开始使用

从源码或候选安装包安装后，可在任意目录用 `bean version` 核对当前执行的二进制。[源码安装](docs/workspace.md#安装和项目配置) · [安装包、升级与回退](docs/install-client.md)

已用 `bean init` 注册的 Git 项目，可以在仓库或关联 worktree 里用 `bean projects --current` 查询绑定的项目，也可传入路径 `bean projects --current PATH`。该查询与 `bean init` 一样适用 Linux、macOS 或 WSL，需要有效 `BEAN_TOKEN`，只从与绑定一致的 `BEAN_ADDR` 读取，不会重新注册。无参数的 `bean projects` 仍列出项目。

### 免密钥快速试用

先跑一次月报改名和签收。这个示例使用两个固定程序，无需模型密钥。需要 Go 1.25 或更新版本和 PostgreSQL 服务端工具，在 Linux 或 macOS 上以普通用户运行。Windows 可以用 WSL。

```sh
git clone https://github.com/16deng/bean-agent.git
cd bean-agent
mkdir -p out/evidence
BEAN_TEST_EVIDENCE_DIR="$PWD/out/evidence" \
  sh scripts/test-postgres.sh go test -count=1 -v -run '^TestTwoFixturePrograms$' ./cmd/bean
```

看到 `PASS` 后，在日志的 `sanitized fixture evidence` 目录里打开 `receipt.json`。按 `actual_path` 找到月报，首行应为「三月账本导出」。收据里可以核对签收人 `main` 和交付文件的 SHA-256。[单机交付说明](docs/ba-02.md)

如果 `pg_config` 不在 PATH，把 `PG_BIN` 指向包含 `initdb` 和 `pg_ctl` 的目录。

### 真实编程演示

在 Linux 上用已登录的 Codex CLI 复跑。沿用上面的 Go 和 PostgreSQL 环境，另需 Git。

```sh
sh scripts/try-coding.sh
```

脚本列出允许的改动范围和方案摘要。输入 `APPROVE` 后，后台会话会在合成账本中修复 `ledger/range.go` 的一个返回表达式。

```diff
- return day > start && day <= next
+ return day >= start && day < next
```

这次修复让月初归入本月、次月首日归入下月。同一套测试中的 8 个具名用例和 891 组遍历输入均通过。当前可复跑的完整路径使用单机样例。[真实会话复跑说明](docs/ba-03.md) · [项目范围](docs/delivery-goals.md)

## 文档

| 想做什么 | 从哪里开始 |
| --- | --- |
| 核对一份方案能改什么 | [批准方案](docs/ba-01.md) |
| 把某一版项目笔记选入任务，隔天核对原文 | [项目笔记版本](docs/project-markdown.md#use-a-saved-version-in-a-coding-task) · [工作机会话的读取预算](docs/knowledge.md) |
| 把工作记录整理成可追溯的项目笔记 | [生成整理稿](docs/project-markdown.md#prepare-a-markdown-draft) · [发布并保留来源](docs/project-markdown.md#publish-a-note-from-a-work-record) |
| 回到原讨论看待签文件 | [待签工作台](docs/pending-desk.md) |
| 核对本次派工的输入与实际写回文件 | [交付差异](docs/ba-delivery-diff.md) |
| 从保存的事件序号续读原讨论 | [讨论事件](docs/discussion-events.md) |
| 在项目目录打开方案批准、退回和签收记录 | [Markdown 检查点](docs/approval-checkpoints.md) |
| 处理重发、断线和失联 | [派工重试](docs/ba-04.md) · [结果补交](docs/ba-05.md) · [失联核对](docs/ba-06.md) |
| 交接本次获准的源码与测试 | [本机编程输入交接](docs/ba-07-inputs.md) |
| 核对退回原因，重新审查修正版 | [版本审查与返工](docs/ba-09-review.md) |
| 在 Linux 上带走已签收的交付 | [导出 ZIP](docs/issue-export.md) |

完整文档按主题导航见 [文档总索引](docs/README.md)。

## 开发

```sh
go build -o ./bean ./cmd/bean
sh scripts/test-postgres.sh go test -count=1 -v ./...
```

服务启动时会核对已登记的 SQL 文件。遇到同名文件发生变化时，参见[数据库迁移摘要与升级说明](docs/migration-digests.md)。

[开发规范](AGENTS.md) · [持续集成](ci/README.md)

<details>
<summary>aw v1.3 设计参考</summary>

- [产品需求](docs/references/aw-v1.3/aw-v1-product.md)
- [技术架构](docs/references/aw-v1.3/aw-v1-architecture.md)
- [实施与验证](docs/references/aw-v1.3/aw-v1-development.md)
- [开发规范](docs/references/aw-v1.3/aw-v1-development-standards.md)
- [软件设计说明书](docs/references/aw-v1.3/aw-v1-sdd.md)

</details>
