# 导出 ledger 已验收交付（MIG-ISSUE-EXPORT-01）

在本机执行 `bean export RUN ISSUE ATTEMPT REV SHA256 OUTPUT_DIR`。先用 `bean delivery RUN` 核对同一份交付的 Issue、Attempt、Revision 和验收 SHA-256；摘要用 64 位小写十六进制。命令不挑选最新版本，访问权限沿用 `bean open RUN` 所用的交付接口，Worker 无权导出。

请选择一个已存在的输出目录。命令以仅当前用户可读写的权限创建压缩包，保留已有同名文件。只有指定验收人已确认摘要、交付已落盘且接口返回的实际文件与摘要一致时才导出。这里的「签收」是服务中已有的验收回执，不是密码学签名；候选文件不能替代实际文件。

成功时，标准输出返回 JSON 字段 `file` 和 `zip_sha256`。文件名为 `bean-run-RUN-SHA256.zip`，其中 SHA256 是交付摘要，`zip_sha256` 则是整个压缩包的摘要。包内依次是未压缩的 `delivery.bin`（实际文件原字节）和 `manifest.json`（来源标识、验收人、输入与输出摘要、交付字节数）。清单不包含原始输入、知识材料、正文摘录或评语。同名同字节可重试；同名异字节报错，保留原件。

验收时，用 `bean open RUN` 的标准输出与解包后的 `delivery.bin` 逐字节比较；独立核对清单字段、字节数和 ZIP 的 SHA-256，再执行一次相同命令确认 ZIP 字节一致。可用 `sh scripts/test-postgres.sh go test ./cmd/bean -run '^TestIssueExportCLI$'` 验证真实落盘、签收及拒绝路径。失败证据仅记录字段名、错误码和摘要，不收集令牌、正文或接口原始响应。
