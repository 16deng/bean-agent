# 从原讨论找回报告写回冲突

工作机交回修改后的报告时，若获准的 `reports/monthly.md` 已被手动修改，`publish` 返回 `preimage_changed`。原文件与独立候选都保留。控制端在同一事务中保存此次读到的原始输入、手改内容和候选的精确字节。相同 Run、尝试和手改摘要只留一份。

以原讨论的 owner 身份运行：

```sh
bean conflicts RUN
bean conflict RUN ATTEMPT CURRENT_SHA256
```

第一条列出 Issue、Run、尝试、路径和三份 SHA-256；第二条以 JSON 的 `base`、`current`、`candidate` 字段返回 Base64 编码的字节。旧版 Run 若未分配尝试编号，第二条的 `ATTEMPT` 填 `-`。重启或手改文件再次变化后，仍能按原摘要查询。数据库升级前已经发生、当时未记录的手改无可恢复的副本。

空文件和不含 UTF-8 文本的手改都能保存。不可读、超出报告字节上限或指向符号链接的文件维持待处理状态。owner 可以查询手改字节。主会话和工作机沿用原收件、交付与签收接口。
