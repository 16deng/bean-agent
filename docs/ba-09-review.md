# BA-09 按确切编程版本审查

`bean draft-code main --review-owner` 让方案所有者独立审查编程交付，再由主会话签收。审查者属于批准版本的一部分。按原有 `approve`、`delegate` 和工作机执行流程完成 Run，取得尝试编号和候选摘要。

候选版本成功完成并提交后，所有者即可用 `bean review-input RUN ATTEMPT SHA` 获取该版本的确切代码字节、目标和获准测试套件摘要，并用 `bean review RUN ATTEMPT SHA approved REASON EVIDENCE` 或 `changes_requested` 记录决定。读取审查输入和记录决定都可以在写回前进行。原讨论可用 `bean review-status RUN` 找回决定、理由和证据。相同决定重发会取回相同记录。已有决定不能改写；要求修改本身不会派生新工作。

主会话的签收是独立步骤：实际文件必须已按原流程写回并与候选版本一致，且该 Run、该尝试、该摘要必须获得批准，才能在满足其余原有签收条件后签收。写回不会替代批准。

首次返工要求该 Run、该尝试、该摘要已记录 `changes_requested`。旧 Run 的 `write_state` 必须为 `written`，`actual_path` 必须为该 Run 预期的编程交付路径。切换 Issue 前，系统还会在同一事务中通过获授权的项目 Host 读取该路径，确认实际文件的字节与保存的候选版本完全一致，且摘要匹配。若尚未写回、没有项目 Host、文件缺失或不可读、或内容已变更，命令会返回 `artifact_pending`，Issue 仍指向旧 Run，且返工命令不会修改文件。退回和写回的先后不限；如果尚未写回，可先由工作机执行 `bean publish RUN`，再由主会话重试 `bean rework RUN ATTEMPT SHA`。

返工成功时，系统沿用批准的原始输入创建新的 Run，原 Issue 编号保持一致，旧 Run 的候选版本和审查记录保持不变。成功命令重发仅取回第一次入队回执，不重新读取旧文件或入队。用 `bean review-versions RUN` 从任一版本查看同一 Issue 下各 Run 的审查结果、退回理由和候选摘要。

对于返工时已验证写回文件并归档的前序 Run，获授权的 `bean open RUN` 读取数据库中与该 Run 摘要一致的原始候选字节。即使原路径的文件随后被删除或修改，显示的仍是当时审查的快照；读取不会恢复或修改该路径。未归档的 Run（包括仅因方案不再生效而失去活动资格的 Run）仍须从实际路径读取摘要匹配的文件，不会回退到数据库快照。历史快照仅供查看，不能替代签收或导出所需的实际文件。修正版仍须满足原始输入校验，并独立通过审查和签收。
