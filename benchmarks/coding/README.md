# BeanBench Coding · 12 题与 96 个计划位

[原排程](https://github.com/16deng/bean-agent/issues/31#issuecomment-7645087844)的静态快照，编号 `BEANBENCH-CODING-MANIFEST-01`。原题含验收说明和后续轮次需求，保留在评测方，仓内只存排程和摘要。没有可归因的模型分数。

## 在仓库根目录复核

使用 Python 3.12 和标准库，不需要服务、凭据或网络。

```sh
python3 -I -B -S benchmarks/coding/validate.py
python3 -I -B -S benchmarks/coding/validate.py --case L1-01-r1-C
python3 -I -B -S benchmarks/coding/test_manifest.py -v
```

首条输出应有 `planned=96 baselines=1/12 ready=false` 和 [清单](manifest.json) SHA-256 `948616065e35006a88689f2a480e1d1ca8f58671dac8aadd99a3e37d977ee301`。校验器只读，使用受信任的版本运行。默认退出 0 只说明计划一致。默认仅核对公开排程与题面摘要，显示 `task_bytes=not-supplied`。评测方另加 `--tasks /绝对路径/tasks.jsonl` 核对原题，须显示 `task_bytes=verified`。指定原件缺失、字节变化、错误 case 或清单变化返回 1。单独执行 `python3 -I -B -S benchmarks/coding/validate.py --require-ready` 必须返回 2 和 `BLOCKED`，本版本不支持启动。用 `--emit` 可只输出重建的清单，不能用它验证现存清单。

## 固定输入与顺序

- [排程](schedule.jsonl)从原组 `BeanBench-R01-evidence.zip` 的 `coding/` 逐字节保留。清单记录私有题面与原生成器的摘要。原包与各文件的 SHA-256 见清单。每行题面用 UTF-8 原字节计算摘要，去掉行末 LF。各组使用相同初始材料、工具权限和分阶段输入。只允许同一计划位在不同阶段继续使用自己的成果。
- 种子 20261212。两轮分别打乱题序，每个配对块再打乱组序。每行原 `slot` 从 1 开始，`case_ids_in_slot_order[slot - 1]` 等于 `block + "-" + arm`。正式第 1 位为 `L1-03-r1-A`。CSV 题 `L1-01` 占第 14–16 位（C/B/A）与第 88–90 位（B/A/C），离线预检不能提前消耗这六位。
- A 为原生单 Agent，B/C 为相同分工、共享记忆和独立审查的 Bean 串行/并行。各 24 位。D 仅关闭 C 的共享记忆，E 仅取消 C 的独立审查。六道消融题的 D/E 各 12 位，复用同块 C。每个计划位只有一条 `planned` 记录，结果、失败和用量另存，不改计划。
- [首题合成仓](https://github.com/16deng/bean-agent/issues/31#issuecomment-7645339120)只锁定 CSV 旧版根提交与树，可用 `--baseline-bundle /绝对路径/baseline.bundle` 额外核对只含该根提交的包摘要。该包为原 CSV01 预检材料的 `project/baseline.bundle`，不随仓库发布。预检方案、参考修复和[离线 Worker 样例](https://github.com/16deng/bean-agent/issues/31#issuecomment-7645639675)都不登记成绩。

## 尚缺的执行条件

清单中的 `planning_commit` 是核对设计时的 BeanAgent 主线。正式运行器提交及二进制、另 11 题基线、全部分阶段材料和隔离评分器仍需逐一固定。Astra Fast 只记录协调偏好。未核实的实际模型、版本、推理强度、各组配置、工具范围、计量能力、等预算或等时间口径、每位总 Token、时限和费用上限均不得推定。整题预算须覆盖全部角色、复核、重试和阶段。

`null` 表示未知。当前准备范围允许的项目模型请求、付费 API、自动模型审查、额外额度与新增费用上限均为 0。补齐输入、正式入口能力、计量和授权后另行生成可审查的新版本，保留本快照及原顺序。不得把清单校验成功视为审批或派工。
