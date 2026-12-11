# bean agent

bean agent 是面向个人的终端 Agent 工作台。第一个试用目标是让用户批准后继续聊天，由主 Agent 自行派工，稍后在同一讨论中交回可签收的文件。

使用 [`bean events`](docs/discussion-events.md) 可以从保存的事件序号继续查看原讨论中的进度。

[交付目标与逐项验收](docs/delivery-goals.md)说明各项边界和通过条件。下面的三份操作说明分别记录方案批准、固定程序交付和真实编程委托的证据。

服务启动时会核对已登记的 SQL 文件。遇到同名文件发生变化时，参见[数据库迁移摘要与升级说明](docs/migration-digests.md)。

以下五份 aw v1.3 设计草案保留了原始名称和内容，供 bean agent 设计时参考。

- [产品需求](docs/references/aw-v1.3/aw-v1-product.md)
- [技术架构](docs/references/aw-v1.3/aw-v1-architecture.md)
- [实施与验证](docs/references/aw-v1.3/aw-v1-development.md)
- [开发规范](docs/references/aw-v1.3/aw-v1-development-standards.md)
- [软件设计说明书](docs/references/aw-v1.3/aw-v1-sdd.md)

BeanAgent 的第一项可运行功能和复测方法见 [BA-01 单机方案批准](docs/ba-01.md)。

[BA-02 单机交付与签收](docs/ba-02.md)提供两个固定程序、真实 PostgreSQL 和可打开的报告，可在没有模型密钥的环境中复测。

[BA-03 真实编程委托](docs/ba-03.md)用两个独立的 Codex 会话修复账本筛选错误，保留失败和通过的 Go 测试、实际源码差异与签收收据。

[BA-07b 编程输入交接](docs/ba-07-inputs.md)说明两个本机进程如何传递并核对已领取 Run 的源码与测试套件。
