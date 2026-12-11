# 安装与升级 BeanAgent

从仓库的当前提交构建 Linux 和 macOS 各两种架构的候选包。构建机器需要 Git、Go、Python 3 和 tar。每个包的版本来自实际构建的提交。输出目录应尚未存在。

```sh
sh scripts/package-client.sh ./packages
```

在 Linux 或 macOS 上选择本机架构的包。先用可信交付渠道给出的 SHA-256 核对压缩包，再解压并在包目录运行安装器。安装机器需要 Python 3。安装器逐文件校验清单、操作系统与 CPU 架构。

```sh
python3 install.py --prefix "$HOME/.local"
export PATH="$HOME/.local/bin:$PATH"
bean version
```

版本核对成功后，进入自己的 Git 项目，按现有工作台配置初始化并运行 `bean`。升级时将新包解压到另一目录，用同一前缀运行安装器，再检查 `bean version`。安装器保留各版程序，通过原子切换 `lib/bean-agent/current` 启用选定版本。非托管同名程序、指向其他目录的符号链接、摘要错误或架构不匹配都会使安装失败。正在执行的进程会继续使用原程序。

回退客户端前先结束当前任务并核对状态格式与数据库迁移的兼容性。用保存的旧包再次运行安装器即可切回该二进制。已有工作台状态和 PostgreSQL 数据由原路径承载，安装和切回二进制均无需迁移数据。

本地工作台需要 Git。Linux/WSL2 的项目检查需要 Bubblewrap。真实模型执行需要已获准登录的 Harness。各平台的包提供相同 CLI，编程工作机的实际能力取决于平台和运行环境。

## 候选包验收

准备两个不同提交的打包目录，从源码目录运行以下命令。脚本核对四种平台包的压缩包摘要、清单和 Go 构建元数据，并在当前机器用临时目录验证安装、升级、回退和项目历史恢复。

```sh
python3 scripts/test-client-packages.py /path/to/previous-packages /path/to/new-packages
```
