# 文档索引

本目录收录 bean agent 的使用说明、核心闭环文档、运维手册与设计参考。仓库根目录概览见 [README.md](../README.md)。

## 入门、安装与工作台

- [bean agent 交付目标](delivery-goals.md)
- [安装与升级 BeanAgent](install-client.md)
- [Git 项目工作台](workspace.md)
- [Bean terminal workbench](tui.md)
- [BeanAgent 极简真终端编排工作台设计蓝图](tui-runtime-blueprint.md)
- [在终端查看和签收指定交付](mux-workflow-delivery.md)

## 核心委托与验收闭环（BA-01 ~ BA-09）

- [BA-01 批准一份具体方案](ba-01.md)
- [BA-02 收下一份真正落盘的报告](ba-02.md)
- [BA-03 单机真实编程委托](ba-03.md)
- [BA-04 重发一个编程派工请求](ba-04.md)
- [BA-05 断线后补交已测过的代码](ba-05.md)
- [BA-06 核对失联的编程尝试](ba-06.md)
- [BA-07b 交接已领取的编程输入](ba-07-inputs.md)
- [BA-08 在途换主](ba-08.md)
- [BA-09 按确切编程版本审查](ba-09-review.md)
- [BA-DIFF-01 核对同一次交付的改动](ba-delivery-diff.md)

## 讨论、待签工作台与交付核对

- [在原讨论找回待签交付](pending-desk.md)
- [讨论决策的 Markdown 检查点](approval-checkpoints.md)
- [打开原讨论的最近评论](discussion-comments.md)
- [从上次的位置读取原讨论的进度](discussion-events.md)
- [Finite follow-up](finite-follow.md)
- [从原讨论找回报告写回冲突](report-conflicts.md)
- [Local Git report rehearsal (MIG-GIT-01)](git-rehearsal.md)
- [导出 ledger 已验收交付（MIG-ISSUE-EXPORT-01）](issue-export.md)

## 知识、项目笔记与工作记录

- [编程任务的知识版本](knowledge.md)
- [Project Markdown (MIG-KNOWLEDGE-MD-01)](project-markdown.md)
- [按批准版本打开原笔记](pinned-note.md)
- [Work notes on an Issue](work-notes.md)
- [读取 owner 已签收交付的精确工作记录](v2-accepted-work-note-read.md)

## Agent 适配、终端、MCP 与运维

- [WORKSPACE-AGY-MAIN-01 用 Antigravity 担任主 Agent](workspace-antigravity-main.md)
- [WORKSPACE-AGY-REVIEW-01 用 Antigravity 审查候选](workspace-antigravity-review.md)
- [WORKSPACE-CODEBUDDY-01 使用 CodeBuddy 开发 Worker](workspace-codebuddy-worker.md)
- [Pair a ledger worker](device-pairing.md)
- [打开人工前台终端](foreground-shell.md)
- [重接本地托管终端](managed-terminal.md)
- [从原讨论读取本地子进程回执](native-session-receipts.md)
- [本地 MCP 工具桥](mcp-tool-bridge.md)
- [在另一套 PostgreSQL 中找回批准和签收文件](cold-restore.md)
- [PostgreSQL 迁移摘要](migration-digests.md)
- [Retry a saved BeanAgent result with systemd](systemd-result-retry.md)
- [RD-02 派工重试基准](bench-rd02-dispatch.md)

## 运行证据与设计参考

- [BA-03 原始运行记录](evidence/ba-03-coding.json)
- aw v1.3 设计参考（原始参考资料，保持原样）：
  - [产品需求](references/aw-v1.3/aw-v1-product.md)
  - [技术架构](references/aw-v1.3/aw-v1-architecture.md)
  - [实施与验证](references/aw-v1.3/aw-v1-development.md)
  - [开发规范](references/aw-v1.3/aw-v1-development-standards.md)
  - [软件设计说明书](references/aw-v1.3/aw-v1-sdd.md)
