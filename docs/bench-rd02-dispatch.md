# RD-02 派工重试基准

这项基准测的是：多个客户端同时提交**同一份已批准任务、同一个请求键**，是否只创建一个 Run，并取回同一份回执。它不测试模型解题能力、Worker 执行耗时、不同任务吞吐或生产容量。

使用一次性 PostgreSQL 数据库。测试从真实 BeanAgent 控制端的本地 HTTP 入口运行，身份、项目以及方案均为合成数据；不启动 Worker，不使用任何模型。先记录待测提交，再使用 Go 1.25 或更新版本、PostgreSQL 服务端工具运行：

```sh
git rev-parse HEAD
BEAN_BENCH_RD02_DISPATCH=1 sh scripts/test-postgres.sh \
  go test -count=3 -v ./cmd/bean -run '^TestRD02DispatchReplayBaseline$'
```

默认回归会跳过此测试。只允许指向隔离的测试库；仓库脚本会创建并清理它。没有 Unix socket 的测试环境可以使用独立的一次性本地 TCP 实例，把其 URL 设为 `BEAN_TEST_DATABASE_URL` 后直接运行同一条 Go 测试。不要使用开发共享库或线上库。

每次测试分别以 1、8、32 个调用者开启六轮；每轮使用一个新批准的方案版本并在同一信号后发出请求。每个调用者的计时包含 HTTP 请求、控制端处理、PostgreSQL 事务以及客户端解析，不包含建项目、拟方案、审批和数据库核对。测试逐轮检查回执完全一致且数据库只多出同一条 `queued` Run。日志记录请求样本数、最近秩 p50/p95、最大请求时延和最大整轮时长。并发 1 的 p95 只有六个样本，不适合单独比较。保留每次进程结果，并记录提交、Go/PostgreSQL 版本、CPU 与环境；不要用最佳一次或单个 p95 作为 SLA。
