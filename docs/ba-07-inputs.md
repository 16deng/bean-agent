# BA-07b 交接已领取的编程输入

编程 Run 已由现有 `POST /v1/runs/{run}/claim` 领取并进入 `preparing` 时，从领取回执取得 `run_id` 和 `attempt_id`。在各自配置了同一可信本机 BeanAgent 地址和现有 worker 身份的环境中，把这两个编号显式交给发送与接收进程。

```sh
bean send-inputs "$run" "$attempt" | bean receive-inputs "$run" "$attempt"
```

发送侧从控制端读取该 Run 在派工时保存的 `ledger/range.go`，并取出与批准方案所记套件摘要一致的 `ledger/range_test.go`。包内的 `run_id`、`attempt_id` 和 `files` 分别标识本次尝试和两件原始文件。每件文件有 `path` 和 Base64 格式的 `data`。

接收侧先从标准输入完整读取一份最多 16 KiB 的 JSON，再向自己的可信控制端查询当前尝试的清单。两件文件的路径和原始字节均匹配清单时，标准输出才会得到完整的同格式 JSON。缺件、额外文件、版本不符、重复或未知字段会使进程以非零状态退出，标准错误输出协议错误码。交接完成后 Run 仍处于准备阶段。

## 控制接口

| 方法与路径 | 成功响应 |
| --- | --- |
| `GET /v1/runs/{run}/attempts/{attempt}/inputs` | Run、尝试编号和两件含原始字节的文件 |
| `GET /v1/runs/{run}/attempts/{attempt}/inputs/manifest` | Run、尝试编号和两条含路径及 SHA-256 的清单记录 |

两个接口都使用 worker 身份，并要求当前尝试属于仍在准备阶段、现行方案经 owner 批准的编程 Run。owner 和 main 请求收到 `scope_denied`，已开工、已换批、错误尝试或报告 Run 收到 `not_found`。收到缺字节时返回 `not_found`，收到不同版本时返回 `artifact_mismatch`。原始套件字节只在发送侧从控制端所持版本取得。

## 复验

在仓库根目录使用 Go 和 PostgreSQL 服务端工具运行下列命令。测试使用临时数据库、合成工程批准及两个具有独立工作目录并通过管道连接的 Bean CLI 进程。

```sh
sh scripts/test-postgres.sh go test -race -count=1 -v -run '^TestCodingInputHandoff$' ./cmd/bean
```

用例核对 173 字节源码和 1018 字节测试套件的完整 SHA-256，也检查上述失败路径。此项验收覆盖同一主机的进程间交接。Mac 与 Linux 双向实机以及绑定尝试的开工各有后续验收。
