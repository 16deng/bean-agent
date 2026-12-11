# Project Markdown (MIG-KNOWLEDGE-MD-01)

The owner can save a named Markdown document in a Bean ledger bound to one project root. Configure the service with its normal owner, main, and worker credentials and `BEAN_PROJECT_ROOT`; use the owner token in `BEAN_TOKEN` for these commands. The store checks the configured Host identity against the ledger binding on every operation. Neither command changes the binding, transfers documents, selects content for jobs, changes draft or approved snapshots, or replaces `knowledge-open REV SHA256`.

```sh
bean knowledge save notes 0 < notes.md
# Save prints one JSON receipt: {"alias":"notes","version":1,"sha256":"…"}
bean knowledge read notes 1 SHA256_FROM_RECEIPT > recovered-notes.md
bean knowledge save notes 1 < revised-notes.md
```

`NAME` starts with a lowercase ASCII letter, followed by up to 63 lowercase ASCII letters, digits, underscores, or hyphens. Save accepts nonblank UTF-8 of at most 8192 bytes, preserving CRLF, Unicode representation, and the presence or absence of a final newline. Read emits only bytes verified against the selected receipt. Bean does not open an output path; the shell controls redirection and can create or truncate that path even when the command fails.

Keep each save receipt as evidence and as the selector for that immutable version. Use expected version `0` only for a new name. A stale save exits nonzero with `stale_revision` on stderr, even when it repeats the exact bytes of a successful save. If a response was lost, the intended version is the original expected version plus one; verify that version with the SHA-256 of the original input rather than blindly advancing the expected version. A digest or version that does not select a saved document returns `not_found`. Main and worker cannot read or save these documents. CLI errors exit nonzero without a success receipt or unverified document bytes.

Local verification command: `sh scripts/test-postgres.sh go test -v ./cmd/bean -run TestProjectMarkdown`. The integration test uses the repository's isolated PostgreSQL schema harness with distinct project roots and launches local services. This patch was prepared from supplied source excerpts only; compilation and tests were not run, and no deployment or live-project evidence is claimed.
