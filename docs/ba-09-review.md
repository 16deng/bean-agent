# BA-09 按确切编程版本审查

`bean draft-code main --review-owner` 让方案所有者独立审查编程交付，再由主会话签收。审查者属于批准版本的一部分。按原有 `approve`、`delegate` 和工作机执行流程完成 Run，取得尝试编号和候选摘要。

候选版本成功完成并提交后，所有者即可用 `bean review-input RUN ATTEMPT SHA` 获取该版本的确切代码字节、目标和获准测试套件摘要，并用 `bean review RUN ATTEMPT SHA approved REASON EVIDENCE` 或 `changes_requested` 记录决定。读取审查输入和记录决定都可以在写回前进行。原讨论可用 `bean review-status RUN` 找回决定、理由和证据。相同决定重发会取回相同记录。已有决定不能改写；要求修改本身不会派生新工作。

主会话的签收是独立步骤：实际文件必须已按原流程写回并与候选版本一致，且该 Run、该尝试、该摘要必须获得批准，才能在满足其余原有签收条件后签收。写回不会替代批准。

首次返工必须同时满足两个独立条件：该 Run、该尝试、该摘要已记录 `changes_requested`，且旧 Run 的 `write_state` 已为 `written`、`actual_path` 为该 Run 预期的编程交付路径。退回和写回的先后不限；若先退回，再在写回前请求返工，命令会返回 `artifact_pending`，Issue 仍指向旧 Run。此时先由工作机对旧 Run 执行 `bean publish RUN` 完成写回，再由主会话重试 `bean rework RUN ATTEMPT SHA`。

返工成功时，系统沿用批准的原始输入创建新的 Run，原 Issue 编号保持一致。成功命令重发取回第一次入队回执。用 `bean review-versions RUN` 从任一版本查看同一 Issue 下各 Run 的审查结果、退回理由和候选摘要，再分别 `bean open RUN` 打开已写回的文件。修正版需要自己的独立审查和签收。
