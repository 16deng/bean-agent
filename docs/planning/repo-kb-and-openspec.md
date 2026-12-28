# 闭环 KB-01：建立仓内 LLM Wiki（`.dev/`）与 OpenSpec 文档治理骨架

> 归属索引：[README.md](README.md) ｜ 路线图：[../roadmap.md](../roadmap.md) ｜ 基线提交：`4edb66e582aa6fcc0c58c5bf432ea8fab32e2eb9`（`master`）
> 状态：**进行中（待独立复测与审查）**

## 1. 问题与交付结果

- **问题**：BeanAgent 已有 441 个 Go 文件与全仓 52 篇 Markdown 文档（其中 45 篇平铺在 `docs/` 下），但缺乏面向 AI 与开发者的按需展开源码索引（`.dev/` LLM Wiki），也缺少 OpenSpec 规范/计划/归档/评审分离结构。新会话接手时不得不全仓翻找源码，且 PR1~PR9 推进后现行契约与历史文档、体验缺陷无法回查对齐。
- **本次唯一可观察结果**：在仓库内落地完整的 `.dev/` LLM Wiki（7 篇）与 OpenSpec 文档治理骨架（`docs/roadmap.md`、`docs/backlog.md`、`docs/spec/`、`docs/planning/`、`docs/reviews/` 共 12 篇），全部引用路径与符号与 `master`（`4edb66e5`）源码一致，且通过文档链接与格式校验。

## 2. 边界与禁区

- **允许范围**：仅新增 `.dev/**` 与 `docs/{roadmap.md,backlog.md,spec/**,planning/**,reviews/**}` 下的纯 LF Markdown 文档。
- **本轮明确不做**：
  - 不修改任何 Go 源码、SQL 迁移或现有 CI 脚本；
  - 不覆盖工作区既有 24 个存在 CRLF 差异的存量文件（包括 `README.md`、`docs/README.md`），避免夹带无关 diff 或干扰 `pr10/stage3-steers`；
  - 不替 Owner 拍板交互形态（纯终端 vs 轻 Web）与 macOS 支持决策，仅在 `docs/roadmap.md` 显式登记待决项。

## 3. 验收条件与查证路径

| 验收项 | 初始条件与操作 | 预期结果 | 查证位置 |
| :--- | :--- | :--- | :--- |
| **正常路径 1 · 链接与格式校验** | 在候选提交上，对全部新增与存量被追踪 `.md` 文件执行与 `ci/check_docs.py` 等价的相对链接可达性、代码块闭合、JSON 示例与 LF 换行检查 | 0 断链、0 未闭合代码块、0 非法 JSON、新增文件 100% 为 LF | 独立复测脚本输出 |
| **正常路径 2 · 源码锚点真实性** | 逐项核对 `.dev/` 与 `docs/spec/` 中提及的文件路径、11 份 SQL 迁移名、HTTP 路由、核心符号与已知体验 Bug 锚点 | 与基线 `4edb66e5` 源码 100% 吻合，未误引用尚未合入 `master` 的 `pr10/stage3-steers` 文件 | 源码交叉核对记录 |
| **正常路径 3 · 最小范围与构建无回归** | 检查 `git diff --name-status master..HEAD` 与 `go build ./...` | 仅包含本闭环新增文档文件（无任何存量文件被误改），Go 模块编译通过 | `git diff` 与 `go build` 输出 |
| **拒绝 / 失败路径** | 模拟在临时副本中制造一条指向不存在文件（如 `zzz_rd06_run_steers.sql`）的 Markdown 相对链接或未闭合代码块，运行校验器 | 校验器稳定返回非零退出码并精确报出断链文件名与行号 | 临时目录反证测试输出 |

## 4. 落地风险自检（前后端 6 问 + 心智防线）

- **后端 1 · 并发与一致性**：本轮为纯文档新增切片，不改动数据库 Schema 与锁序；全部采用新增文件，与在途分支 `pr10/stage3-steers` 零文件冲突。
- **后端 2 · 逻辑与异常闭环**：严格区分「源码核对事实」与「待拍板/在途项」；`pr10/stage3-steers` 仅在文字中注明“在途未合入 `master`”，不建立指向该分支独有文件的相对链接，避免 `master` 侧 CI 断链。
- **后端 3 · 单机资源边界**：`.dev/tech/` 按 4 个技术域拆分为精简专题页，确保新会话按需展开只读 1～2 篇即可定位入口，不引入大上下文膨胀。
- **前端 1 · 真实操作习惯**：本轮不改动运行时 UI；但将 `internal/mux` 已核实的全部 P0 体验缺陷（退出坏终端、`^G` 假提示、鼠标与复制）登记进 `docs/spec/mux-terminal-ux.md` 与 `docs/backlog.md`。
- **前端 2 · 工作流与防破坏**：保留全部存量 `docs/ba-*.md` 路径与既有 24 个工作区文件不动，避免破坏既有外链或干扰并行开发分支。
- **前端 3 · 慢操作与防呆**：本轮无运行时慢接口改动；已将 `runEditor` 持锁阻塞与 `statusMsg` 闪失纳入冻结体检记录 [2026-12-25 基线体检](../reviews/2026-12-25-repo-and-ux-baseline.md) 作为下一切片输入。
- **心智防线（Answerability）**：全部路由鉴权、锁序、符号与缺陷均逐行对照 `master`（`4edb66e5`）核实；通过临时副本断链与未闭合围栏反证校验器有效性；本闭环完成双子代理工程验收前不开新并行文档切片。

## 5. 收口条件

独立测试子代理与独立审查子代理均通过且无阻塞项后，本闭环工程验收通过；合入 `master` 后将本文件加日期前缀迁入 [archive/](archive/README.md)。
