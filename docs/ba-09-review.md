# BA-09 按确切编程版本审查

`bean draft-code main --review-owner` 让方案所有者独立审查编程交付，再由主会话签收。审查者属于批准版本的一部分。按原有 `approve`、`delegate`、工作机执行与写回流程取得 Run、尝试编号和候选摘要。

所有者用 `bean review-input RUN ATTEMPT SHA` 获取这个版本的代码、目标和获准测试套件摘要；然后用 `bean review RUN ATTEMPT SHA approved REASON EVIDENCE` 或 `changes_requested` 作出决定。原讨论可用 `bean review-status RUN` 找回决定、理由和证据。相同决定重发会取回相同记录。已有决定不能改写；要求修改本身不会派生新工作。只有该尝试、该摘要收到批准，并且原写回和签收条件都满足，主会话才能签收。

被退回后，当前主会话运行 `bean rework RUN ATTEMPT SHA`，沿用批准的原始输入创建新的 Run，原 Issue 编号保持一致。该命令重发取回第一次入队回执。用 `bean review-versions RUN` 从任一版本查看同一 Issue 下各 Run 的审查结果、退回理由和候选摘要，再分别 `bean open RUN` 打开已写回的文件。修正版需要自己的独立审查和签收。
