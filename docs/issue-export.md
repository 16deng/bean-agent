# 导出 ledger 已验收交付（MIG-ISSUE-EXPORT-01）

在 Linux 上执行 `bean export RUN ISSUE ATTEMPT REV SHA256 OUTPUT_DIR`。先用 `bean delivery RUN` 核对同一份交付的 Issue、Attempt、Revision 和验收 SHA-256；摘要用 64 位小写十六进制。命令按给定版本导出，访问权限沿用 `bean open RUN` 所用的交付接口。工作机身份会被拒绝。macOS 的扩展 ACL 验收完成之前，`bean export` 返回不可用。其他平台仍可用已有的 `bean open RUN` 读取交付。

选择一个已存在、由当前用户独占写入的本地目录。命令在 Linux 上以 0600 创建归档，在最终文件名上核对字节，并保留已有同名文件。只有指定验收人已确认摘要、交付已落盘且接口返回的实际文件与摘要一致时才导出。这里的「签收」是服务中已有的验收回执，不是密码学签名；候选文件不能替代实际文件。

成功时，标准输出返回 JSON 字段 `file`、`zip_sha256` 和 `durability_confirmed: true`。文件名为 `bean-run-RUN-SHA256.zip`，其中 SHA256 是交付摘要，`zip_sha256` 则是整个压缩包的摘要。包内依次是未压缩的 `delivery.bin`（实际文件原字节）和 `manifest.json`（来源标识、验收人、输入与输出摘要、交付字节数）。清单不包含原始输入、知识材料、正文摘录或评语。同名同字节的归档只有在归当前用户所有、且未授予组用户或其他用户任何权限等安全检查通过时才可重用；同名文件不符合条件时报错，不覆盖原件，也不修改其权限。

尝试同步输出目录后，命令按原绝对路径重新打开该目录（不跟随路径末级的符号链接），核对设备号和 inode，并通过重新打开的目录描述符再次核对最终文件名下的归档。如果目录绑定或归档无法重新确认，命令以非零状态退出，不返回路径或持久性回执，也不删除原目录中的归档。目录被移走时，已完成的归档可以留在移走后的原目录中。回执只反映本次检查，不保证路径或文件不受之后的外部修改影响。

若输出目录同步失败，但目录绑定及归档仍通过复核，命令保留归档、以非零状态退出，同时在标准输出返回路径和 ZIP 摘要，标记 `durability_confirmed: false`。这表示复核时归档可见，但不能确认它在崩溃后仍会保留。不要为重试删除或移动归档；待目录可以正常同步后，原样重跑命令，确认退出状态为零且 `durability_confirmed` 为 `true`。如果归档仍在且通过安全和字节检查，命令会重用它；如果归档已不存在，命令会重新发布。没有回执不表示目录中没有归档。

验收时，用 `bean open RUN` 的标准输出与解包后的 `delivery.bin` 逐字节比较；独立核对清单字段、字节数和 ZIP 的 SHA-256，再执行一次相同命令确认 ZIP 字节一致。可用 `sh scripts/test-postgres.sh go test ./cmd/bean -run '^TestIssueExportCLI$'` 验证真实落盘、签收及拒绝路径，用 `go test ./internal/project -run '^TestIssueExportDirectory(SyncRetry|ReplacedDuringSync)$'` 验证目录同步故障、恢复及目录换位时拒发回执。失败证据仅记录字段名、错误码和摘要，不收集令牌、正文或接口原始响应。
