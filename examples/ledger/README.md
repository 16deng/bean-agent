# 按月导出账本

这个 BA-09 样例按 `Asia/Shanghai` 的日历月份筛选账目，按输入顺序生成含本地日期、金额和备注的 UTF-8 CSV。输入使用带时区偏移的 RFC 3339 时间戳和以分计的有符号整数。金额固定输出两位小数。

每条备注都按 UTF-8 校验。时间戳支持 UTC、[RFC 3339 规定的数字偏移](https://www.rfc-editor.org/rfc/rfc3339#section-5.6)及小数秒。使用 Go 能表示的时间点，闰秒输入会报错。

在仓库根目录执行下面的命令，可从[两笔合成账目](testdata/transactions.csv)生成三月 CSV，并与[预期文件](testdata/2026-03.csv)逐字节比对。

```sh
go run ./examples/ledger/cmd/export-month 2026-03 < examples/ledger/testdata/transactions.csv | cmp - examples/ledger/testdata/2026-03.csv
go run ./examples/ledger/cmd/export-month 2026-04 < examples/ledger/testdata/transactions.csv
go test ./examples/ledger/...
```

第一笔发生在上海时间 2 月 28 日 23:59:59，第二笔发生在 3 月 1 日 00:05。三月导出仅含第二笔，四月导出仅含表头。Go 程序也可以复用 `ledger.ExportMonth(dst, src, month)`。读取或解析失败时不会输出部分报表，写入失败时会返回错误。

本样例可用于复核 BA-09 的 CSV 交付物。退回旧版、复验新版及按版本签收仍需在对应讨论中执行并留证。
