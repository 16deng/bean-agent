# BA-06 首次读回错误的独立复测

实现 `sol_22_port`，独立复测 `sol_07_qa`。本证据提交以 `f138891244ad3fb01afd2e74bc3e594b7d018934` 为父，候选树为 `6fb47689bf66774bffb294ba7363f4332e9e9611`。它保留精确候选供复跑。产品 [#22](https://github.com/16deng/bean-agent/pull/22) 实际采用另一修复 `6c0373c5e9f7a711c3120b0fcd968c434f7e9b21`，由 GitHub 合入 `191274f7c9cda19c8c4bd6556af8cfd273b4142f`。

旧基准 `c9bbceed9f6d1acab10fa48d28e8c0c172e150a4` 的两件文件完整后第一次读取返回 EIO 时，错误登记一次 `needs_check`。修订 `f138891244ad3fb01afd2e74bc3e594b7d018934` 在同一注入点保持 `running`，发送、写回和失联登记均为零。控制端重启后，原 Run 与尝试补交 173 字节、SHA-256 `bcc8632054b8594c588ac769c47c8e6178f36ed377e767c9c59f1e68c06c243c`，`applied`、交付一次、签收零。

部分写保留摘要，缺件或人为修改均不发送且保留现存文件。错误完成回执阻止写回，错误写回回执保留本地候选，匹配凭据恢复后才清除。实际 CLI 与临时 PostgreSQL 16.16 的 8 项普通、竞态及原 7 项故障全部通过，候选、冻结合成树的全库构建、vet、测试和竞态均通过。[脱敏记录](results.txt)

10:31 冻结主线 `8de98e6b3fd5673d505fd467d80722c8ea723344`，合成树 `53fea291840d573a410e978c8e79a860ede18d56`。10:37 北京时间用 `git ls-remote refs/heads/master` 读取 `0ecbe836ed8f9acfe58278e53d79c9de75d44023`，合成树 `532f4c64d15a425caaea8e2fd94b330f47a5e636`。后一棵树的磁盘故障、失联、补交、换主、审查和退回联合竞态通过。实际产品集成树与公共候选单列。[公共候选和实际集成](public-a.md)

这里用固定协议子进程、回环故障及合成身份。真实 Codex 实验独立验证保存结果以前的失联，分别绑定旧候选 `c9bbceed` 和 `f138891`。[原生证据](https://github.com/16deng/bean-agent/blob/bd323b8fcea629f6daadf0e8d71825ac5fbf745d/docs/evidence/ba06-native-observation/README.md) · [旧头回执](https://github.com/16deng/bean-agent/pull/22#issuecomment-7607605410) · [原实际审查](https://github.com/16deng/bean-agent/pull/22#issuecomment-7607540774)

在 Linux 检出证据分支，准备 Go、C 编译器、Python 3.10 以上版本和完整 PostgreSQL 服务端工具。可通过 `PG_BIN` 指定安装目录。从检出根目录执行。脚本使用临时数据库及独立源码归档。

```sh
git fetch https://github.com/16deng/bean-agent.git refs/heads/master
bash docs/evidence/ba06-outbox-readback/replay.sh . io
bash docs/evidence/ba06-outbox-readback/replay.sh . all
```

红测的第一次读回子例按预期失败，外层脚本校验确实记录了失联且部分写对照通过。修复及合成树应通过。[复跑脚本](replay.sh) · [磁盘注入](outbox_boundary_qa.go) · [回执断言](outbox_eio_qa_test.go)