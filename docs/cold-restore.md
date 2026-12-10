# 在另一套 PostgreSQL 中找回批准和签收文件

`scripts/verify-cold-restore.py` 在私有临时目录里建立测试项目。第一次启动取得原讨论的批准、文件签收和一份显式选入的笔记。停下控制端后用 `pg_dump` 保留数据库，并分别保留选定报告及签收文件。原数据库集群停止并清理后，脚本在第二套集群用 `pg_restore` 还原，再用实际 `bean show`、`bean delivery` 和 `bean open` 核对两次批准、选中笔记和签收文件的字节。

在可用的 Go、Python 3 和 PostgreSQL 环境中运行：

```sh
output=$(mktemp -d)
go build -o "$output/bean" ./cmd/bean
python3 scripts/verify-cold-restore.py --bean "$output/bean"
```

`PG_BIN` 可指定 `initdb`、`pg_ctl` 所在目录；`PG_DUMP`、`PG_RESTORE` 可指定与服务端兼容的客户端程序。成功输出包含两套独立集群、原绑定根目录、Issue、Run、两份摘要和已签文件摘要。脚本还用损坏的副本和已有手改分别验证拒绝路径。错误发生后不会留下半份还原数据，原手改和未选文件仍可读取。

本闭环覆盖原绑定目录仍在时的恢复，即控制端所检验的设备号与 inode 保持一致。另一台实体机器或新复制出来的项目目录需要单独验收目录映射与授权。
