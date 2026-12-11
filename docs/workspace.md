# Git 项目工作台

`bean workspace` 接入一个已有提交的 Git 仓库。主 Agent 在工作台内讨论需求并拟定子任务。项目所有者批准方案摘要后，调度器按依赖执行获批任务。每次执行在独立的 Git 工作树运行，审查者收到候选的补丁和测试。最终补丁可以在原工作台打开，由项目所有者签收确切版本。

## 安装和项目配置

使用 Go 1.25 或更新版本，在 BeanAgent 源码目录将 `bean` 安装到用户目录。

```sh
mkdir -p "$HOME/.local/bin"
GOBIN="$HOME/.local/bin" go install ./cmd/bean
export PATH="$HOME/.local/bin:$PATH"
bean version
```

这会让当前 shell 优先从安装目录查找 `bean`。用 `command -v bean` 核对实际找到的路径。`bean version` 或 `bean --version` 显示该二进制的模块版本、构建时的完整修订号和工作树状态。`dirty` 表示构建时源码有未提交改动。Go 可能将本地开发构建的版本记为 `(devel)`。从源码包安装或构建时省略版本控制信息，修订号和工作树状态会显示 `unavailable`。

更新时从目标源码版本重复安装，再运行 `bean version` 对照目标修订号。版本查询不需要项目初始化、Agent、数据库或网络。下文使用 `bean` 指代安装的程序，也可以用绝对路径 `"$HOME/.local/bin/bean"` 运行。

在 Git 源码目录运行以下命令，可用独立的 HOME 和安装目录试装并替换二进制。第一次查询可与 `git rev-parse HEAD` 对照，替换后修订号和工作树状态应为 `unavailable`。

```sh
(
  set -e
  check_dir=$(mktemp -d)
  trap 'rm -rf -- "$check_dir"' EXIT
  export HOME="$check_dir/home"
  export GOBIN="$HOME/.local/bin"
  mkdir -p "$GOBIN"
  go install ./cmd/bean
  git rev-parse HEAD
  (cd "$HOME" && "$GOBIN/bean" version)
  go install -buildvcs=false ./cmd/bean
  (cd "$HOME" && "$GOBIN/bean" version)
)
```

工作机需要 Linux 或 WSL2、Git、允许用户命名空间的 Bubblewrap。使用 SSH 重连时，主机还需装好 tmux，并已有可登录的 SSH 服务。Codex 使用 Linux 原生 CLI 的既有登录。Claude Code 需配置其脚本模式支持的认证。配置文件里保存 CLI 名称和模型选项，凭据由各 CLI 的认证环境提供。[Claude Code CLI 参考](https://code.claude.com/docs/en/cli-reference)

在项目仓库之外准备一份配置。例如，这个 Go 项目准备让 Codex 担任主 Agent、Claude Code 担任一个工作角色，另开独立审查会话。`context` 是主 Agent 在讨论中能看见的文件。`knowledge` 登记可以按任务选入的 Markdown 文件。选择仓库中已提交的实际路径。

```json
{
  "main": "lead",
  "reviewer": "reviewer",
  "parallelism": 2,
  "revisions": 2,
  "agents": {
    "lead": {"kind": "codex"},
    "backend": {"kind": "codex"},
    "frontend": {"kind": "claude"},
    "reviewer": {"kind": "claude"}
  },
  "checks": {
    "unit": {"argv": ["go", "test", "./..."]}
  },
  "context": ["README.md"],
  "knowledge": []
}
```

`model` 可按 Agent 设置。用 `command` 指定 CLI 路径时仅接受操作者的配置。已有适配器也可以登记为 `"kind": "command"`，接收标准输入的一份 JSON 请求，从标准输出返回 `{"session":"原生会话编号","text":"响应正文"}`。这类适配器由工作台所有者自行安装并信任。项目内容和模型响应都不会被拼接为 shell 命令。

项目检查在无网络的 Bubblewrap 内读取工作树。`/tmp` 可写。通过 `read_only_toolchain` 列出系统目录以外必须挂载的工具目录，例如 `/usr/local/go` 或项目依赖缓存，并在相应的检查参数中指定缓存环境变量。检查所需依赖须提前准备。每项检查最长三分钟，记录真实退出码和最多 16 KiB 输出。

在有提交的 Git 项目中，首次使用时指定自己的 Agent 配置。BeanAgent 在 Git 的共享管理目录中登记项目身份，在用户主目录的 `~/.bean-projects` 中保存讨论和任务。初始化时使用的工作树是该项目配置的执行目录。

```sh
cd /absolute/path/to/project
bean workspace init . /absolute/path/to/config.json
bean
```

之后在该仓库的任一分支、关联工作树或子目录运行 `bean`，都能回到同一段讨论。从另一工作树进入时，任务继续使用原先配置的执行目录。若执行目录已移动，须恢复其路径才能继续。重新克隆到同一路径时，首次使用会提示初始化。

已有自定义状态目录的用户可将 `BEAN_WORKSPACE` 设为原目录。若启动提示旧状态缺少项目身份，进入最初配置的执行工作树，确认当前仓库对应这段历史，再执行一次 `bean workspace --state "$BEAN_WORKSPACE" bind-project`。该操作为已有历史登记项目身份。初始化与首次绑定需要对 Git 共享管理目录有写权限。

已登记的工作台会在读取项目上下文或启动任务前核对配置的执行工作树。执行目录换成另一个仓库时，可以用显式状态目录回看历史、回执和补丁。恢复原执行工作树后可继续派工。

`bean workspace attach` 从电脑终端或 SSH 进入工作台，自带调度器。SSH 断开后，在同一账号下再次执行该命令可接回已有 tmux 会话。使用 `bean workspace desk` 可以直接打开前台工作台。`Tab` 切换讨论、任务、Agent、收件箱、知识和终端，方向键选择，`Enter` 打开，`q` 返回。按 Ctrl+P 打开菜单可直达主对话、任务列表或 Inbox，按 Esc 返回原处。由操作者在 Terminal 中打开的 shell 进入项目原目录。

终端宽度达到 100 列时，主对话、任务和 Inbox 左侧显示会话栏，标明当前对话或 Inbox。打开 Ctrl+P 菜单可以折叠或展开会话栏，光标保留在原处。窄屏自动使用单栏，重新展开终端会恢复本次会话的选择。确认方案或交付版本时使用整屏。

查看详情时，方向键按终端行滚动。Markdown、代码和 Diff 以文本显示，长行按实际列宽在完整字素之间换行。制表符按每四列展开，终端控制字符和方向控制符以空格显示。用 `bean workspace patch ISSUE` 导出原始补丁。

## 接入外部 harness 与选择模型

用适配器把外部 CLI 接进现有工作台，再由原生 CLI 管理登录和模型。Multica 的自定义 runtime 分别配置可执行文件、参数和兼容协议，并从执行机查询模型。Herdr 在原生终端启动 CLI，通过状态与会话事件跟踪它。BeanAgent 则通过适配器的标准输入与输出交接工单和原生会话编号。[Multica Runtime 配置](https://github.com/multica-ai/multica/blob/main/CLI_AND_DAEMON.md#custom-runtime-compatibility-targets) · [Herdr Agent 集成](https://github.com/herdrdev/herdr/blob/master/docs/next/website/src/content/docs/agents.mdx)

Codex、Claude Code 和外部命令适配器都使用同一套执行与模型查询接口。讨论、拟稿、开发、审查和汇总通过请求中的 `role` 表明当前职责。开发请求交接本工单获准的文件版本，审查请求交接候选的补丁、摘要和测试结果。适配器回传原生会话编号和答复，工作台负责校验候选、执行项目检查和记录签收。外部命令应在成功时只向标准输出写一份 `{"session":"…","text":"…"}`，失败时以非零退出。每次调用在独立的临时目录运行。

把一个已安装的适配器登记为 Agent。下面的 `reviewer.json` 以 [Antigravity 审查适配器](https://github.com/16deng/bean-agent/pull/63) 为例，将路径换成本机的实际路径。

```json
{
  "kind": "command",
  "command": "/absolute/path/to/bean-antigravity-review",
  "args": ["--agy", "/absolute/path/to/agy"],
  "model_flag": "--model",
  "models_argv": ["/absolute/path/to/agy", "models"]
}
```

```sh
bean workspace set-agent reviewer ./reviewer.json
bean workspace models reviewer
bean workspace use-model reviewer MODEL_ID
```

`set-agent` 创建或替换单个 Agent 的配置。要接到审查环节，名称须与初始化时的 `reviewer` 角色一致。开发 Agent 可在方案的任务中按名称选择。`models_argv` 可选，工作台在临时空目录查询并显示 CLI 返回的模型列表。目录查询使用独立进程。`model_flag` 表示适配器接受的长选项，模型 ID 会作为单独的参数传入。采用 `model_flag` 时，把原先写在 `args` 里的模型选项移出。Codex 和 Claude Code 直接沿用各自原生的模型选项。

把 `MODEL_ID` 换成对应 CLI 支持的模型 ID。若适配器有默认模型，可用 `bean workspace use-model reviewer --default` 清除工作台选择。配置变更后重新拟定未批准的草稿。已批准任务使用方案内保存的 Agent 配置，包括返工时使用的模型。

接入支持多个提供商的 harness 时，可直接将原生查询命令写入 `models_argv`。例如 Pi 支持 `["pi", "--offline", "--no-extensions", "--no-mcp", "--list-models"]`。Pi 从本机配置读取提供商，其模型 ID 与适配器使用的参数格式以各自文档为准。[Pi 模型配置](https://docs.pi.dev/latest/models)

## 从方案到签收

1. 在 Discussion 里输入需求，和主 Agent 确认范围。用 `/plan 描述` 让主 Agent 拟订任务。
2. 在 Issues 选中工单后按 Enter，直接进入该任务的对话输入区。按 Ctrl+G 浏览讨论，再按 `p` 查看固定提交、文件、执行角色、依赖与检查。`q` 返回上一层，`m` 回到项目主对话。打开 Inbox 的 `Review plan`，按 `a` 核对待批版本并按 `y` 批准。按 `n` 或 Esc 返回原详情。也可在 Discussion 使用 `/approve 方案SHA256`。两个无依赖且分别获准修改不同路径的任务可以并行。
3. Inbox 顶部列出需要你处理的事项。选中 `Review plan` 可查看当前待批方案，`Check attempt` 可查看需要核对的尝试编号和原因，`Check integration` 可核对组合交付的问题，`Accept delivery` 可查看待签收版本的补丁和检查。按回车只打开详情。下方仍可查阅历次候选，等待上游依赖的任务可在 Issues 查看。退回理由保存在相应尝试，调度器在获准的返工次数内把原候选和核对意见送回工作角色。每个新候选都需要自己的审查。
4. 所有任务经审查后，工作台组合候选并重跑项目检查。主 Agent 汇总结果。打开 Inbox 中的 `Accept delivery` 查看补丁和检查，按 `a` 核对签收目标，再按 `y` 确认。调整终端大小后，按 `a` 重新核对同一版本，再确认。终端太小时可放大，或按 `n` 回到原详情。交付版本变化时，重新从 Inbox 打开最新版本。也可在主对话使用 `/accept 任务号 交付SHA256`。

打开主对话后可直接输入，最近消息显示在输入区上方。按 Enter 发送，Ctrl+J 换行。Tab 保存草稿并切换工作台页面，Ctrl+G 保存草稿并浏览对话历史。浏览时选中 `Talk to …` 后按 Enter 可回到输入区。方向键左右移动，Home 和 End 移到当前行首尾。终端支持括号粘贴时，多行代码整段进入同一草稿。需要执行 `/plan` 等命令时，单独提交一行。每条消息最多 8,192 个 UTF-8 字节。

输入中的草稿定期保存在私有项目状态目录，正常返回或退出时再保存一次。重开主对话输入区即可恢复最后落盘的草稿。Codex 正在准备发送时，按 Ctrl+C 可退出并保留尚未提交的草稿。应用收到后会将消息写入讨论历史，再等待 Agent 的回应。若回应失败，工作台会提示消息已保存，历史中可查到这条消息。

Codex 担任主 Agent 时，Discussion 在完整回复前显示原生文本增量和最近的工具状态。回复期间输入区保持可用，可以编辑下一条草稿，当前回复结束后即可发送。已保存的回复在输入区上方按终端宽度换行，较长的回复可按 Ctrl+G 到历史中阅读全文。Claude Code 和外部命令按当前适配器返回整段答复，期间显示等待状态。

同一工作台的连续普通主对话会在原 Codex thread 中开启新回合，随后只发新消息。建立新 thread 时提交新消息、当前选定的已提交项目资料，以及同一授权范围内已收到完整答复的一段近期对话。历史保留在本地，旧版记录和待核对消息等无法确认归属的内容不会发给新 thread，工作台提示上下文范围缩小。项目、Git 提交、Agent 配置、登录来源或对话记录变化，以及原生进程退出时，旧 thread 失效。提交前发现变化时，工作台保留草稿，用户核对后可再次提交。正文已保存但答复未能确认时，历史会标记待核对，工作台不会自动重发。 [Codex 在原 thread 中开启新回合](https://learn.chatgpt.com/docs/app-server#start-a-turn)

在 Issues 选中一个 Issue 后按 Enter，最近评论会显示在输入区上方，光标落在输入区。用 Tab 缩进，按 Enter 保存到当前 Issue 后可继续输入。Ctrl+G 保存草稿并切到只读讨论，此时可以按方向键滚动、按 `p` 看计划、按 `q` 返回、按 `m` 回主对话或用 Tab 切页。按 `i` 回到该 Issue 的输入区。每个 Issue 与主对话各用自己的草稿，讨论与计划的浏览位置在本次工作台会话中分别保留。

按 Enter 只把正文保存到当前 Issue。形如 `/approve` 的文本原样记录为评论，`@` 提及沿用评论规则。看到 `Message saved to issue #N` 表示消息已记入该 Issue 的工作台历史。审批可通过 Inbox 的方案确认或主对话的显式命令提交。

按 Ctrl+S 保存消息，并尝试发给同一获批 Issue 唯一正在执行且拥有活跃 Codex 回合的任务。每个活跃回合接收一条这样的消息。输入区保持在原 Issue，回执显示在上方。`Codex received` 表示 App Server 已确认收到。回合结束时，Agent 返回的匹配答复显示为 `Task Agent reply`。无唯一接收者时正文仅保存在历史。明确拒绝显示 `Delivery failed`。缺少确认或答复时，原 Issue 保留待核对状态。重新打开工作台可查回执，原消息不会被自动重发或交给另一回合。 [Codex 活跃回合补充输入](https://learn.chatgpt.com/docs/app-server#steer-an-active-turn)

也可以通过命令行操作同一工作区。

```sh
bean workspace discuss "讨论项目需求"
bean workspace plan "将已讨论的改动分成可核对的任务"
bean workspace approve PLAN_SHA256
bean workspace run
bean workspace status
bean workspace comment 1 api "@backend 请保留现有客户端的返回格式"
bean workspace patch 1 > /tmp/bean-change.patch
bean workspace receipt 1
bean workspace accept 1 DELIVERY_SHA256
```

其中 `run` 适合没有打开工作台的终端。`run --watch` 会持续等待获批任务，`attach` 开启的工作台已有调度器。`patch ISSUE TASK ATTEMPT` 和 `receipt ISSUE TASK ATTEMPT` 可打开较早的候选。用 `git apply --check /tmp/bean-change.patch` 在准备接收补丁的工作树检查适用性。签收记录对应测试过的补丁、检查输出与摘要，实际应用由操作者决定。

状态显示 `needs_check` 时，先核对上次执行现场，再用 `bean workspace retry TASK "核对记录"` 预约。若结果已完整写入、只有登记中断，重开调度器会从原尝试的收据继续。`bean workspace use-main AGENT` 可为后续前台讨论选择已配置的主 Agent，已批准的任务沿用其批准时的配置。

文件交付支持 UTF-8 文本文件的修改、新增、删除和显式改名。任务按明确路径授权，模型拿到所选内容，该次 Markdown 规则固定在方案提交。工作树包含获批提交的项目文件，供隔离检查使用。源工作树的暂存与未暂存编辑保留原样。

改名时，同一项获批任务的 `write` 列表须包含原路径和新路径。工作 Agent 在 `changes` 中返回一项。

```json
{"path":"scripts/new.sh","rename_from":"old.sh"}
```

改名保留原文件字节与可执行位。原路径须指向现有普通文本文件，新路径须空缺，两条路径均须经过真实目录。每个端点只可在本次候选中使用一次。修改与新增继续提交 `content` 字符串，删除提交 `content: null`，改名只提交上面的两个字段。`bean workspace receipt ISSUE` 的 `changes` 保留两个路径。`bean workspace patch ISSUE` 中该改动以删除原路径和新增目标路径呈现，可用 `git apply --check` 校验。

## 工程复验

从 BeanAgent 源码目录运行以下工作台测试。使用真实 Git 和 Bubblewrap、固定响应的 Agent 测试进程。

```sh
BEAN_TEST_WORKSPACE_BWRAP="$(command -v bwrap)" go test -count=1 -v ./internal/workspace
```

在 Linux 上运行联合终端回归，可从裸 `bean` 输入需求、拟稿并批准，查看退回的候选和返工后的交付，再核对补丁并签收。40×20 和 80×24 的真实 PTY 使用固定 Agent、临时 Git 仓库和 Bubblewrap，核对候选、回执及原工作区字节。

```sh
BEAN_TEST_WORKSPACE_BWRAP="$(command -v bwrap)" go test -count=1 -v ./cmd/bean -run '^TestWorkspaceWorkflowPTY$'
```

以下命令在 40 和 80 列的真实 PTY 复验中文与多行粘贴、断开后的草稿恢复、一次发送和终端属性恢复。Agent 响应由固定脚本提供。

```sh
go build -o /tmp/bean-discussion ./cmd/bean
python3 scripts/test-discussion-composer.py /tmp/bean-discussion
```

在同样的列宽复验指定 Issue 的评论保存、两项任务与主对话的草稿隔离，以及命令形状的正文。夹具只用固定程序拟定两个未批准任务，写入结果从私有工作台账本核对。

```sh
python3 scripts/test-issue-discussion.py /tmp/bean-discussion
```

### 跨 harness 协作复验

在 Linux 或 WSL2 上安装 Go、Node.js 24、Git、Bubblewrap、Claude Code 和 Pi 后，从源码目录运行以下命令。复验使用 Claude Code 2.1.341 和 Pi 1.8.0。两个原生 CLI 的模型请求都指向临时回环端点，由固定响应提供推理结果。

```sh
node scripts/test-workspace-harnesses.mjs "$(command -v claude)" "$(command -v pi)" "$(command -v bwrap)"
```

Claude Code 拟定两项有依赖的工单。批准后，Pi 先交付接口文件，独立会话审查其补丁，Claude Code 再读取通过审查的上游文件版本并完成调用方变更。脚本检查批准前无开发请求、切换模型后已批准工单按原模型运行、两项项目检查通过、子工单摘要不能签收组合补丁，以及最终摘要可以签收。成功输出含两次开发交付、六次回环请求和最终交付摘要。
