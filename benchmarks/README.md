# BeanBench · R01 并发重复派工

回答一个问题。多个客户端带同一幂等键、同一内容同时派发获批的 Issue，控制端能否返回同一回执，数据库中是否仅有一条匹配的 queued Run？

## 复跑

在可信的 BeanAgent 克隆中，以非 root 用户使用支持 `--no-lazy-fetch` 的 Git、Python 3.12+、仓库要求的 Go、可用的 PostgreSQL 服务端工具。用 `PG_BIN` 指定工具目录或确保 `pg_config` 可用。预先缓存 Go 模块，并获得 [#147](https://github.com/16deng/bean-agent/pull/147) 的固定测试对象。若本地都已具备，直接执行第二段。评估期间即使在部分克隆中也禁用按需取回。

```sh
go mod download
git fetch origin refs/pull/147/head
git cat-file -e '1a887d9231d2fc80f152f91d860552dbffb21c82^{commit}'
```

```sh
python3 -B -m unittest discover -s benchmarks -v
python3 -B benchmarks/run_r01.py r01.jsonl
# 用相同夹具测试另一个可信的本地提交
python3 -B benchmarks/run_r01.py base.jsonl --commit 660d3719d5cf89f6434bedf0f3aa75f3697331f8
```

只执行本地可信提交的归档内容，不包含工作树改动。运行器自身的两个 Python 文件必须与 HEAD 一致。运行器从固定提交取原测试及其启动脚本，在临时副本内建立一次性回环数据库、实际 HTTP 控制端与合成项目。不会修改当前工作树、复用外部测试库或自动拉取夹具。缺少 Git 对象、冲突的同名夹具、启动失败或测试异常都会返回非零。已有输出文件一律拒绝覆盖。

## 如何判读

- 一次实验一条 JSONL。每组 1、8、32 个并发客户端各运行 6 轮，共 18 个独立派工目标、246 个回执。原夹具逐轮检查每个响应及真实表中的行数、Run ID 和状态。只有包、父测试、三个子测试按序完整通过，样本数和时间字段也符合夹具输出时才算通过。
- `samples` 保存夹具实际提供的三个组级记录，保留 Go 时长单位。P50、P95 为各组请求的最近秩，burst_max 是最慢一轮从放行到全部返回的时间。不要把三组分位数合成总体分位数。小样本及共享 CPU 影响时延，此处没有速度门槛。
- `wall_ns` 包括归档、建库、编译、执行和清理。Go 测试本身限时 90 秒。非零退出（含 Go 超时）记作失败，缺行、跳过及解析失败也不能计入通过。失败保留归类，不将任意控制台文本、环境变量或数据库地址拷入 Trace。所有已启动的实验都应列入统计。
- `runner_commit`、`git_commit`、`dataset_version` 分别标识运行器、被测代码和夹具。此次无代码编辑，初末提交相同。聚合实验没有单一 Run、Attempt 或角色，不可得的用量、费用与阶段耗时均为 JSON `null`。原夹具不提供单请求明细。
- 本次只验证入队一致性。未启动 Worker，不覆盖实际执行、交付、模型、故障恢复或跨产品排名。
