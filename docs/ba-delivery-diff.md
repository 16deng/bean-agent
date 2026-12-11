# BA-DIFF-01 核对同一次交付的改动

主会话或本人可以在签收前运行 `bean diff RUN`，逐行比较本次派工时保存的输入与同一 Run 已写回的实际文件。该命令沿用 `bean open` 的 `BEAN_ADDR`、`BEAN_TOKEN` 和交付读取接口。从 `bean inbox` 取得编号后即可调用，客户端可从任意目录执行。支持原路径报告、独立版本报告和 `ledger/range.go` 的编程试用交付。

以 BA-02 的版本化报告为例，运行 `bean diff 1` 后，标准输出是一行 JSON。下面为同一对象的展开格式。[BA-02 单机交付与签收](ba-02.md)

```json
{
  "run_id": 1,
  "actual_path": "bean-deliveries/run-1/reports/monthly.md",
  "input_sha256": "c5ddf2d0808f922b23f6a70f6efffb55321857c75f08d205e762609c8735de35",
  "output_sha256": "bacf8a091cb8254d771e0e84dff728f1f3c006a96aa77fc91602f3da0e26c630",
  "changed": true,
  "removed": [{"line": 1, "text": "# 账本导出\n"}],
  "added": [{"line": 1, "text": "# 三月账本导出\n"}]
}
```

`removed` 的行号对应输入，`added` 的行号对应实际文件。两组行号分别从 1 开始，按升序列出。每项 `text` 保留该行的 LF，文件末行没有换行时也按实际字节呈现。重复行有多种等价对齐时，匹配长度相同的分支优先删除输入行。文件内容相同时，`changed` 为 `false`，两个数组均为空。文件大小上限为各 8192 字节。

| 条件 | 结果 |
|---|---|
| Run 未写回，或实际文件缺失、不可读、摘要已变化 | `artifact_pending` |
| 交付回包不完整或校验失败 | 读取失败或 `artifact_mismatch` |
| Run 不存在、身份未认证或使用执行者身份 | `not_found`、`unauthenticated` 或 `scope_denied` |

失败时退出码非零，标准输出为空。`bean diff` 是只读命令。查看后，指定验收人可使用 `bean accept RUN SHA256`。

## 独立复测

在临时 PostgreSQL 环境运行以下命令。[BA-01 环境](ba-01.md)

```sh
sh scripts/test-postgres.sh go test -count=1 -v ./cmd/bean -run '^TestDeliveryDiff'
sh scripts/test-postgres.sh go test -count=1 -v ./cmd/bean -run '^TestCodingContract$'
```

用例核对两个身份输出一致、执行者被拒、只有归档候选时拒绝输出、文件缺失或被修改、旧报告路径、内容相同和签收状态。另用本机 HTTP 测试替身验证异常回包，并核对重复行、末尾换行和大小上限。编程用例使用固定源码和真实 Go 测试套件。
