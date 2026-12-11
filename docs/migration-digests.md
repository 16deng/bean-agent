# PostgreSQL 迁移摘要

BeanAgent 的[迁移实现](../internal/store/postgres/migrations.go)复用了 AW 提交 `72271b32d11c82ec3aabca91cec36204a8fe7444` 中 `internal/store/postgres/store.go` 的迁移摘要机制。旧表 `bean_migrations` 仍只有 `name text PRIMARY KEY` 一列，旧版本可以继续使用 `INSERT INTO bean_migrations VALUES($1)`。摘要单独存入 `bean_migration_digests`。SHA-256 按二进制内嵌的 SQL 原始字节计算，注释、空白和换行都计入，不做归一化。

- `applied` 表示执行了本地文件，文件名和摘要随迁移在同一事务提交。
- `local_baseline` 表示旧表已有同名记录但没有摘要。首次发现本地文件时只记录当前字节的摘要，不重放 SQL。这不能证明旧版本实际执行了哪些字节。

摘要不验证当前数据库模式。本地没有对应文件的已登记迁移不会补记摘要，其已有摘要和 SQL 效果保持不变。文件再次出现时，有摘要就核对原记录，没有才建立 `local_baseline`。

## 启动失败时

`migration digest mismatch` 会阻止打开数据库。错误给出内嵌文件名、已记录摘要和本地摘要，两份摘要均为十六进制。用 `sha256sum` 核对可信发布版本构建时实际嵌入的 SQL 文件，排查版本和换行差异。用与已记录摘要匹配的可信构建恢复启动。需要变更 SQL 时新增迁移文件，不改已登记文件。不要关闭校验，也不要手改任一登记表。

## 临时库复测

[兼容性测试](../internal/store/postgres/migration_compat_test.go) 覆盖旧版写入和分支间切换。下面的命令会启动一个仅本次测试使用的 PostgreSQL 实例。它从空库开始，测试结束时自动移除。在仓库根目录运行即可。

```sh
sh scripts/test-postgres.sh go test -race -count=1 -v -run '^TestMigration(Digest|Compat)' ./internal/store/postgres
```
