# 在另一套 PostgreSQL 中找回批准和签收文件

`scripts/verify-cold-restore.py` 在私有临时目录里建立测试项目。第一次启动取得原讨论的批准、文件签收和一份显式选入的笔记。停下控制端后用 `pg_dump` 保留数据库，并分别保留选定报告及签收文件。原数据库集群停止并清理后，脚本先校验这两份选定文件的字节与目标路径不存在，再把它们以当前 uid 新建为 `0600` 私有文件、写入并用文件描述符恢复原普通权限位，然后才执行 `pg_restore --single-transaction --no-owner --no-privileges`。成功后再用实际 `bean show`、`bean delivery` 和 `bean open` 核对两次批准、选中笔记和签收文件的字节。

在可用的 Go、Python 3 和 PostgreSQL 环境中运行：

```sh
output=$(mktemp -d)
go build -o "$output/bean" ./cmd/bean
python3 scripts/verify-cold-restore.py --bean "$output/bean"
```

`PG_BIN` 可指定 `initdb`、`pg_ctl` 所在目录；`PG_DUMP`、`PG_RESTORE` 可指定与服务端兼容的客户端程序。成功输出包含两套独立集群、原绑定根目录、Issue、Run、获准笔记摘要、从项目目录重新读取的原报告摘要和已签文件摘要，以及以下测试证据：损坏的数据库归档会失败且清走本次新建文件；损坏的已选文件副本与已有手改会在 `pg_restore` 前被拒绝；每次拒绝后都用 `pg_dump --schema-only` 证明目标数据库仍是这套私有合成集群里的空白 schema；恢复后的两份选定文件仍是当前 uid，并保留源文件的受限 mode。

本闭环只覆盖这套验收夹具里的私有合成集群、显式选定文件和原绑定目录仍在时的恢复，即控制端所检验的设备号与 inode 保持一致。它没有声明更广泛的生产备份恢复能力，也没有证明任意崩溃时的原子性。另一台实体机器或新复制出来的项目目录需要单独验收目录映射与授权。
