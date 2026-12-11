# BA-06 原生替代尝试独立复测

一次受控的旧尝试退出后，核对停工并在同一 Run 启动已预约的替代尝试。替代尝试由真实原生 Codex 修复合成账本 Go 源码并执行获批测试。旧尝试的迟到结果进入历史归档。控制端重启后，从原讨论仍能分别打开历史源码和当前交付，交付继续待显式签收。

## 被测版本

| 版本 | 对象 | 证据 |
| --- | --- | --- |
| 原生替代尝试候选 | `75eb365648e4500e378ac3c116d902e0c53e5adb` | [观察](candidate/observations.json) · [实跑结果](candidate/native-test.txt) · [环境和时间](candidate/provenance.txt) |
| 候选与 #27 当前头的隔离联合树，包含 #28 | `508dfec4d2b70229037f64528a014088e9931a19` | [观察](joint/observations.json) · [实跑结果](joint/native-test.txt) · [环境和时间](joint/provenance.txt) · [六项归档测试](joint/archive-tests.txt) |

联合树使用 [#27](https://github.com/16deng/bean-agent/pull/27) 的 `da1119c24500c546a802a6585b79031084dc1013` 和原生候选生成。原始合并树为 `c529e1a899ff371936006006da572c1ecbf96f5c`。重建脚本只在临时 Git index 中拼合 `cmd/bean/main.go` 的帮助行和 `docs/ba-06.md` 两段末尾说明。两项都使用同一个公开 Go overlay，SHA-256 为 `721f3093e1d8a0a12c93527279f351812c181a85799fd72849bb9f44869e357c`。[合并树脚本](testdata/join_ba06_list.py) · [Go 夹具](testdata/native_resume_test.go)

## 从 GitHub 重放

准备非 root 的 Linux 环境，以及 Git、Bash、Go、PostgreSQL 服务端工具和已登录的原生 Codex CLI。联合树重建还需要 Python 3。`PG_BIN` 可指向含 `initdb`、`pg_ctl` 和 `postgres` 的目录。复测使用 WSL2 Ubuntu 24.04.5、Go 1.27.5、PostgreSQL 16.16 和 Codex CLI 0.174.0，原生会话实际返回 `gpt-6.2-sol`。本机 Codex 登录和相应模型访问权限由重放者提供。

```bash
git clone --branch codex/evidence-ba06-native-resume https://github.com/16deng/bean-agent.git bean-ba06-replay
cd bean-ba06-replay
set -e
ba06_tmp=$(mktemp -d)
ba06_replay=docs/evidence/ba06-native-resume/testdata
ba06_candidate=75eb365648e4500e378ac3c116d902e0c53e5adb
bash "$ba06_replay/replay.sh" . "$ba06_candidate" "$ba06_tmp/candidate"
ba06_joint=$(python3 "$ba06_replay/join_ba06_list.py" .)
test "$ba06_joint" = 508dfec4d2b70229037f64528a014088e9931a19
bash "$ba06_replay/replay.sh" . "$ba06_joint" "$ba06_tmp/joint"
for ba06_variant in candidate joint; do
    sha256sum "$ba06_tmp/$ba06_variant/previous.go" "$ba06_tmp/$ba06_variant/current.go"
done
```

脚本归档指定的 Git 对象，用 `go test -overlay` 运行夹具。每次运行都启动独立的临时 PostgreSQL 和回环 HTTP 控制服务。重放目录中可查 `observations.json`、两份源码和本地诊断日志。联合树另跑 `list-late` 分页、精确 `open-late`、迟到归档隔离及客户端摘要绑定测试。公开记录只收录复测所需的合成文件摘要、版本和测试名称。

## 独立观察

| 检查 | 原候选和联合树均观察到 |
| --- | --- |
| 原尝试与核对预约 | 真实退出的受控 Go 子进程仅把筛选条件改成不完整的 `day == start`。合成主会话登记失联，合成所有者用实际退出事实核对，并预约不同的尝试号。 |
| 原生替代尝试 | 一个真实 Codex 编程工作会话继续 `ledger` 讨论的 issue 1、Run 1。Go 回归退出码为修复前 1、修复后 0，当前交付是 173 字节。 |
| 迟到归档与重启回读 | 测试把受控旧进程留下的 159 字节源码按旧尝试补交，得到 `late_result_archived`。实际终止并重启控制端进程后，`open-late` 和原讨论的 `open` 分别回读与两份原件逐字节相同的内容。初始源码和写回的活动版本均完整。 |
| Run 与签收状态 | 重启后 Run 数为 1。当前交付为 `awaiting_acceptance`，无签收者或签收摘要。 |

| 文件 | SHA-256 |
| --- | --- |
| 初始项目源码 | `d13de7b0c3da553bf4d84077e5004f0b3e902c9a17e56f17ebb6e6aa72a552ba` |
| 159 字节旧尝试归档 | `000fede116344c92b497589930ea895a69c7ca1d1d7bcd0ba22d4035be2703f2` |
| 173 字节活动交付 | `bcc8632054b8594c588ac769c47c8e6178f36ed377e767c9c59f1e68c06c243c` |

首次探针留存的旧源码和当前源码均为 173 字节，重算都得到 `bcc8632054b8594c588ac769c47c8e6178f36ed377e767c9c59f1e68c06c243c`。该探针只能证明两次读取返回相同内容，无法判断旧结果是否覆盖了活动交付。本轮两份不同摘要的源码分别核对了归档和交付。

此次覆盖同一 WSL2 环境、临时 PostgreSQL、一个受控旧进程和一个真实原生 Codex 替代会话。跨物理设备、真实用户授权及实际业务签收另行验收。
