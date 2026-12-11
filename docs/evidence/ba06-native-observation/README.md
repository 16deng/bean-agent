# BA-06 真实工作会话失联

候选 `c9bbceed9f6d1acab10fa48d28e8c0c172e150a4`。2026-12-11 10:18:08–10:18:34（UTC+08:00），在 WSL2 Ubuntu、Go 1.27.5、临时 PostgreSQL 16.16 和 Codex CLI 0.174.0 上实测。测试 owner 批准合成账本的 `InMonth` 修复，main 和 worker 使用两条独立的真实 `gpt-6.2-sol` 会话。

## 实际结果

main 通过真实工具派工。worker 读取批准的 `ledger/range.go` 和 `ledger/range_test.go`，调用真实 Go 测试，收到 `TestInMonth` 退出 1。模型随后修改了自己的临时工作区，应用返回改后摘要 `bcc8632054b8594c588ac769c47c8e6178f36ed377e767c9c59f1e68c06c243c`。worker 再次调用 `bean_go_test` 时，透明代理在转发该调用前终止了自己启动的 worker app-server 子进程。这次断开发生在红测已送达、临时修改已应用，但尚无绿测或可补交文件时。

| 核对项目 | 实际观察 |
| --- | --- |
| 开工和失联 | Run 1、尝试 `URM3E6JOS5FLYQSZERM2XPAZDT`。同一尝试收到一次 `running` 开工回执和一次由 main 登记的 `needs_check`；重启控制端后读回同一 `needs_check` 回执。 |
| 会话与事件 | 两个 app-server 子进程和两条会话，只有一次 worker 领取。数据库中有 1 个 Run、1 个 Issue、1 次开工、1 条 `needs_check`、0 条交付、0 条签收。 |
| 文件 | 项目原件仍是 173 字节，SHA-256 为 `d13de7b0c3da553bf4d84077e5004f0b3e902c9a17e56f17ebb6e6aa72a552ba`。修复只出现在 worker 的临时工作区。交付文件和待补交文件都没有生成。 |

通过回执只保留新建合成会话的线程标识、摘要、工具名称和控制端收据。代理转发真实协议，按原生沙箱预检实际使用的 CLI 和辅助程序路径恢复临时配置里的两条安装路径规则，其余文件访问、网络和拒绝规则沿用候选。 [通过回执](observed/receipt.json)

首轮真实故障注入同样完成了红测、私有工作区修改、子进程终止和失联登记。测试器随后使用了错误的 `/v1/runs/1/delivery` 路由查重启状态，该轮在这里失败。修正为 `/v1/threads/ledger/deliveries/1` 后，用新临时 PostgreSQL 和新的两条真实会话完成了上面的全部断言。此前两次运行分别在 Linux CLI 选择和代理沙箱预检阶段停止，未开启模型会话。 [首轮真实运行诊断](observed/first-real-run.json)

`needs_check` 只记录原尝试的失联观察。安全重跑仍需另行核对副作用和授权。本轮使用本机回环与进程级故障注入，物理断网、跨真机互派、核对后重试、完整绿测交付和产品业务签收留待各自验收。

## 复跑

需要 Linux、Git、支持候选 `go.mod` 的 Go、Python 3、可启动临时实例的 PostgreSQL 工具，以及已有登录的原生 Codex CLI。可通过 `PG_BIN` 指定 PostgreSQL 工具目录，通过 `QA_NATIVE_REAL_CODEX` 指定实际 CLI 路径。脚本使用现存的 CLI 登录，不复制认证数据。一次复跑会调用一条真实 main 会话和一条真实 worker 会话。

在包含对应提交的 BeanAgent Git 仓库根目录运行。`replay.sh` 检查 Git 归档中的完整提交号，随后用 Go overlay 加载证据夹具。每次使用新的结果目录。

```bash
head=c9bbceed9f6d1acab10fa48d28e8c0c172e150a4
git cat-file -e "$head^{commit}" || git fetch --no-tags origin "$head"
work=$(mktemp -d /tmp/bean-observation.XXXXXXXX)
git -c core.autocrlf=false -c core.eol=lf archive --format=tar --output="$work/candidate.tar" "$head"
bash docs/evidence/ba06-native-observation/replay.sh "$work/candidate.tar" "$work/observed"
```

预期测试通过，启动器以退出码 1 报告原尝试 `needs_check`，结果目录包含脱敏 `receipt.json`、`test.log` 和两个 app-server 的筛选事件。模型线程与尝试编号每次不同。 [复跑脚本](replay.sh) · [透明代理](testdata/codex-proxy.py) · [复测断言](testdata/native_cut_test.go)

使用此目录脚本另起临时项目和数据库复跑，2026-12-11 10:22:48–10:23:15（UTC+08:00）再次通过，尝试 `6EOX6TNZZVBOZVG4ZAFJ3B2I5F`，仍为一次开工、一次失联、零交付、零签收和零待补交文件。

## 重跑修复后的候选

独立复测于 2026-12-11T10:31:15+08:00 至 10:31:43+08:00 在候选 `f138891244ad3fb01afd2e74bc3e594b7d018934` 完成。同一份公开测试和代理只更新归档校验的目标提交。两条独立的真实 GPT-6.2 Sol 会话运行获准的 Go 任务。工作机跑出红灯后在临时区编辑源码，第二次测试尚未转交时工作进程被切断。原 Run 1、尝试 `KNP4KULX6MUAHNPNLDMWXW2HTF` 只有一次开工和一次失联登记。控制服务重启后仍待核对，原件字节不变，零交付、零签收、零待补交文件。[本次脱敏回执](observed/repaired-head-f138891.json)

使用本页所列环境及现有 CLI 登录，在证据分支的工作树运行下面的命令。

```bash
head=f138891244ad3fb01afd2e74bc3e594b7d018934
git cat-file -e "$head^{commit}" || git fetch --no-tags origin "$head"
work=$(mktemp -d /tmp/bean-repaired-observation.XXXXXXXX)
git -c core.autocrlf=false -c core.eol=lf archive --format=tar --output="$work/candidate.tar" "$head"
cp -R docs/evidence/ba06-native-observation/testdata "$work/testdata"
sed "s/^expected=c9bbceed9f6d1acab10fa48d28e8c0c172e150a4$/expected=$head/" docs/evidence/ba06-native-observation/replay.sh > "$work/replay.sh"
bash "$work/replay.sh" "$work/candidate.tar" "$work/observed"
```

本次中断在工作机保存合格结果以前发生。已经保存结果、随后暂时读不到文件的情况使用单独的磁盘故障试验。物理断网、跨机运行和真人业务签收均未在这里测试。

## 对实际合入主线的候选复验

公共候选 `6c0373c5e9f7a711c3120b0fcd968c434f7e9b21` 与上述本机备选都从 `c9bbceed9f6d1acab10fa48d28e8c0c172e150a4` 分出。主线采用公共候选。使用上节同一组命令，将第一行的 `head` 设为公共候选即可重放。夹具和断点均未改变。

本次从 `2026-12-11T10:41:16+08:00` 到 `2026-12-11T10:41:44+08:00`，两条不同的 GPT-6.2 Sol 真实会话，Go 红测退出 1，然后工作机在临时工作区编辑源码。再次申请运行 Go 测试时，测试器只中断这次工作进程。Run 1、尝试 `Q44CQ244NRZIAM55O5BFQMLY5P` 一次开工、一次待核对，控制服务重启后状态和原件保持，零交付、零签收、零待补交文件。[公共候选的脱敏回执](observed/public-head-6c0373c.json)

[#22](https://github.com/16deng/bean-agent/pull/22) 后于 `2026-12-11T10:42:45+08:00` 合入 [master](https://github.com/16deng/bean-agent/commit/191274f7c9cda19c8c4bd6556af8cfd273b4142f)。本试验证明真实工作进程在产出合格结果之前中断时的行为。落盘之后故障、硬件断线和真人业务签收另行记录。
