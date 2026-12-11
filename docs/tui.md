# Bean terminal workbench

Run `bean tui` from a foreground Linux or macOS terminal. It uses the same `BEAN_ADDR` and `BEAN_TOKEN` configuration as the other Bean clients. The service must be running. Press q or Ctrl-C during startup or any pending view request to cancel it and restore the terminal. Startup does not draw until the initial status and comments reads both succeed. The backend authorizes every request; owner and main tokens are supported and worker tokens are rejected.

The workbench writes through a private nonblocking controlling-terminal descriptor, without changing the shell's stdout flags. A single writer keeps only the latest waiting repaint. A stalled output reader does not prevent quit or termios restoration. The writer checks cancellation between writes and polls in intervals of at most 20 ms. After restoring termios, shutdown makes a best-effort attempt to leave the alternate screen: the writer starts no new cleanup write after its 100 ms deadline, though a final poll can extend that attempt by up to 20 ms, excluding scheduling delays. If the terminal remains full, the escape sequence may be missing or incomplete; draining the PTY after exit cannot retry it. These limits do not guarantee that the terminal emulator has displayed any bytes.

| Key | View |
| --- | --- |
| `1` | Project/Main discussion: the current ledger thread's status and comments |
| `2` | Issues: the delivery-backed Issue index with Issue and Run IDs and statuses |
| `3` | Issue details: choose an exact Issue/Run pair from the index, then press Enter |
| `4` | Sessions/terminal: native session receipts (#42), not live terminal state |
| `5` | Results inbox: deliveries with recorded result digests, not the #40 action queue |
| `6` | Project files: known actual paths reported by delivery inspection |

Use `j` and `k` to move through the index or scroll text, Enter to open the selected row, `b` to go back, `r` to refresh, and `q` or Ctrl-C to quit. Enter also opens Issue details directly from view `2`. Receipts cannot be attached to or launched. There are no write routes, commands, or permission changes.

Project files lists the paths returned by authorized delivery inspection. A file preview in Results or Project files rechecks the selected delivery identity, digests, and known path. Verified bytes are displayed as a preview, preserving printable wide characters such as Chinese and escaping terminal controls. Use the existing CLI to read the exact file bytes.

This first slice is scoped to the single ledger thread and to records the existing APIs return. It does not implement multi-project switching, state filters, or donor-only Issue fields. Index views read the inbox and inspect its Run IDs sequentially; they do not poll or show cached data on fetch failure.
