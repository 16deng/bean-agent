# BeanBench Coding 登记和复算

BEANBENCH-CODING-REGISTER-01 只读脱敏材料。运行本命令不会派工或调用模型。

## 从原排程复算

Python 3.12 标准库。把 [R01 原包](https://github.com/16deng/bean-agent/issues/31#issuecomment-7645087844) 中的 `coding/schedule.jsonl` 作为第一个参数。文件 SHA-256 必须是 `3025d5d620e69012d08a7a7d49607d7dd48123dbeb2ec016e180803aab9fa4d2`。排程由清单组维护。

```sh
python3 -IBS benchmarks/coding_report.py coding/schedule.jsonl --examples benchmarks/coding_examples.jsonl
python3 -B -m unittest discover -s benchmarks -p 'test_coding_report.py' -v
```

空账本的 `formal.total` 为计划 96、执行 0、成功 0、失败 0、无法评分 0、未跑 96，成功率和用量均为 null。该结论只覆盖提供的记录。A、B、C 各 24，D、E 各 12。每一块的 C 只计一次。执行等于成功、失败和无法评分之和。未跑等于计划减执行。每组及总体都要跑满且可评分才输出对应成功率。

[示例](coding_examples.jsonl) 为独立的 `offline_examples` 分区。L1-01 第一轮第 14、15、16 位的数字、版本和摘要都是虚构的，分别演示自主通过、人工介入后通过、失败。第 14 位的两个 Agent 输入合计 100、输出 15、费用 6 微美元，整题墙钟 1 秒。第 16 位缺费用，所以合计费用未知。示例不能写入正式账本。

## 真实证据的边界

| 已有工程证据 | 版本 | 原件 SHA-256 | 正式位 |
|---|---|---|---|
| [L1-01 固定补丁验收](https://github.com/16deng/bean-agent/issues/31#issuecomment-7645339120) 的 verdict.json | `99a9662c1697515ae2ce52ae8ea600d4755be901` | `c3941483b0af30ece5b449f3b6adfa5a999938c60e0d4f96f327fff161625a90` | 0 |
| [P0 隔离来宾](https://github.com/16deng/bean-agent/issues/31#issuecomment-7645639675) 的 greeting.txt 已交付回执 | `3e1a6a40fae6ba1589e7a6026402c66321e217e6` | `9b347e233c7fe2c59504386e62b74c5c6325706c91b3d9e468601011791219e5` | 0 |

## 登记受信任的正式回执

待模型配置、整题预算、超时、比较口径、题目、独立评分与授权冻结，且实际用量可核查后，由执行方和独立复核者准备以下文件。当前计划清单未授权执行。工具仅校验来源文件、字段和摘要一致性，无法鉴别出票人真实性、漏报或独立性。不要用外部作答、固定程序、排队或预检填位。

```sh
python3 -IBS benchmarks/coding_report.py coding/schedule.jsonl --evidence sources --add batch.jsonl --save ledger-1.jsonl
python3 -IBS benchmarks/coding_report.py coding/schedule.jsonl --evidence sources --ledger ledger-1.jsonl
```

追加时同时指定旧 `--ledger` 和新的 `--add`、`--save`。任一错误整批拒绝，目标必须未存在。登记单队列串行，保留旧版、未完成、失败和干预证据。后续补评分另存复核版并保留旧文件，同一版本不许重复占位。

每行一个已实际调用模型的计划位。字段见示例，正式 `kind` 为 `real_model`。A 用 native，B 至 E 用 bean。每个摘要对应 sources 中以摘要为文件名的脱敏原件，只有协议可共享。

- `protocol_sha256` 指向冻结清单 JSON。核对 source_sha256.schedule.jsonl、bean_agent.formal_runner_commit、configuration 中的 model_version、reasoning_effort 和 usage_meter_verified 为真，以及 authorization.formal_execution 为真。原始授权、预算与配置仍须独立查验。
- `trace_sha256` 指向同位执行方的 JSON，至少包含该行除自身摘要以外的全部字段，保留可回查的 Run、Attempt、交付与计时来源。A 记录原生会话对应的脱敏标识。整题 wall_ns 用单调时钟从开始至结束，含等待和重试。sum_slot_wall_ns 是逐题之和，无法据此推断并发批次历时。
- calls 每次调用一条含独立 receipt_sha256 的增量，汇总所有角色、阶段、重试和审查。cached_tokens 属于输入，不重复加。费用只收有来源的整数微美元。任一缺值用 null，相应总和也为空。
- interventions 为每次人工介入的回执摘要列表，原件记录时间、动作和原因。确认无介入用空列表，未知用 null。grade 为 pass、fail 或 null，明确判定须有 grade_sha256 关联独立评分回执。无判定、介入状态未知的通过或手改后通过计无法评分，已介入的通过另计 assisted_passes。失败保留。
