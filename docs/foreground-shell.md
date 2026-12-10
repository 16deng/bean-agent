适用范围：仅用于 BeanAgent 的 AW HUMAN 前台交互能力迁移，命令为 `bean shell`。该命令只允许真实前台终端启动，不接受任何参数，不提供程序化输入通道，不会注入任务文本、凭据或模型输出到终端。

使用方法：
1. 在 Linux 或 macOS 的交互式终端中直接执行：`bean shell`
2. 进程会以前台方式切换为 `/bin/sh -i`，保留正常键盘输入、Ctrl-C 行为和 shell 退出码。
3. 若 stdin 或 stdout 不是 TTY，应直接失败并提示需要前台终端。
4. 其他平台必须拒绝执行，不做降级模拟。

验证方法：
1. 运行 `scripts/test-foreground-pty.py --bean /path/to/bean`
2. 脚本会先验证非 TTY 拒绝，再通过真实控制 PTY 验证前台交互、人工输入可见性与退出码 23。
3. 测试仅使用合成夹具，不读取用户凭据，不依赖 shell 历史。
