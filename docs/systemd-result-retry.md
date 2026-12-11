# Retry a saved BeanAgent result with systemd

Use this Linux user service for a specific Run and Attempt whose tested result is already saved in the worker outbox. The service retries an incomplete connection or response to the original control address. It exits after confirming the matching result and write receipt. A returned authorization, attempt or artifact error ends the command and preserves the pending file for inspection.

Install the BeanAgent binary at `~/.local/bin/bean` and copy [the unit](../contrib/systemd/bean-agent-result@.service) to `~/.config/systemd/user/`. Create `~/.config/bean-agent/results/recover.env` with mode `0600` and supply all five values in the file. Use the original loopback control address, its worker credential and an absolute outbox path dedicated to that control address. Set the Run and Attempt from the original worker output.

```ini
BEAN_ADDR=127.0.0.1:8389
BEAN_TOKEN=WORKER_TOKEN
BEAN_OUTBOX=/home/me/.local/state/bean-agent/project-outbox
BEAN_RUN=1
BEAN_ATTEMPT=ORIGINAL_ATTEMPT
```

```sh
systemctl --user daemon-reload
systemctl --user start bean-agent-result@recover.service
systemctl --user status bean-agent-result@recover.service
journalctl --user -u bean-agent-result@recover.service
```

The journal receives the same result and write receipt as a successful foreground retry. To stop waiting, use `systemctl --user stop bean-agent-result@recover.service`. Incomplete attempts retain their outbox bytes. The foreground equivalent is `bean retry-result RUN ATTEMPT --wait` with the same address, credential and outbox.
