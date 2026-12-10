# 打开人工前台终端

在交互终端执行 `bean shell` 后可以直接输入命令。BeanAgent 先向内核核对标准输入和输出是否为终端、当前进程组是否为两者的前台进程组。通过后以固定的 `/bin/sh -i` 接管当前进程，退出状态交回调用者。此入口只接受命令名，终端输入由操作者控制。

Linux 和 macOS 有对应的系统实现。在 Linux 可用下列命令复验真实控制 PTY 中的合成键盘输入及退出码 23，还可验证无 TTY 和持有终端的后台进程组均被拒绝。

```sh
python3 scripts/test-foreground-pty.py --bean /path/to/bean
```

本轮设备证据来自 Linux。macOS 实机、手机 SSH 和 tmux 接回各自需要独立的运行记录。
