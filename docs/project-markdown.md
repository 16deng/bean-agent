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

Run `sh scripts/test-postgres.sh go test -race -count=1 -v -run TestProjectMarkdown ./cmd/bean` to verify exact versions, restart, concurrent saves, and isolation. The fixture uses separate PostgreSQL schemas, project roots, and local service processes.

## Find a note

Use `bean knowledge search` to list note receipts or pass a keyword to match a literal substring in the alias or saved Markdown. Search uses the latest visible version of each alias, and matches the exact UTF-8 bytes of the keyword. The owner searches the current versions of all notes in the bound project. The current main searches versions already shared in owner-approved plans. A newer, unshared version stays private even when it has the same bytes as a shared version.

The result contains only aliases, version numbers, and SHA-256 digests. Each page contains up to 32 receipts in alias order. When the result contains `next_after`, pass that alias with the same keyword to continue. For an unfiltered listing, pass an empty keyword when continuing.

```sh
bean knowledge search '部署'
bean knowledge search '部署' "$NEXT_AFTER"
bean knowledge search '' "$NEXT_AFTER"
```

For Markdown that meets the task note rules below, use a returned receipt with `draft-code --knowledge-version` to select the exact version. Search pages reflect the library as each page is read. A receipt continues to identify its immutable version after a newer version is saved.

## Approve two notes for one coding Run

The owner can select two distinct notes from the bound project. Use the alias, version, and SHA-256 from each save receipt, give a reason for each selection, and set the shared budget in bytes (1–8192).

```sh
bean draft-code main --knowledge-pair 2048 \
  calendar 1 "$CALENDAR_SHA" 'Verify month boundaries' \
  audit 2 "$AUDIT_SHA" 'Check rounding rules'
bean show "$REV"
bean approve "$REV" "$PLAN_SHA"
```

Use `show` to review `knowledge_manifest` before approval. The plan digest binds both exact sources, the order and reasons, and the budget. The claim and delivery also carry the manifest. Saving a new version creates another selectable version while the approved task keeps its original sources.

With `bean live-code REV SHA256`, the worker requests one layer at a time using the approved alias and `title`, `summary`, or `full`. The server charges the exact UTF-8 bytes to a shared budget on that Run. The budget persists through server restart and applies across concurrent reads of either note. A layer that would exceed the remaining budget is refused in full. If a response is lost, its committed bytes still count. A fresh Run starts with the budget of its approved manifest.

The bound project, active owner approval, current started Attempt, and exact source alias, version, and digest govern each read. The legacy `--knowledge-version` and inline note paths retain their existing layer tools. `knowledge search` uses the library's single-note sharing rules. Replacement of a worker through `resume-code` is covered by its own acceptance workflow.

The Linux tests below use real Bean CLI and PostgreSQL, with Python 3 as fixed protocol peers. They replay the approved versions after saving new ones, run the real red/green Go fixture, and verify a race for the remaining bytes after service restart.

```sh
sh scripts/test-postgres.sh go test -race -count=1 -v -run '^TestProjectKnowledgePair' ./cmd/bean
```

## Prepare a Markdown draft

Use owner or current main credentials to prepare a draft from one or more exact work-note receipts in the bound project. Each record contributes the first paragraph after its first nonblank line. The draft uses that first line when there is no readable summary. BeanAgent renders excerpts as literal text and includes the Issue, Run, Attempt, note ID and SHA-256 for each source. [Work-note receipts](work-notes.md) · [Knowledge layers](knowledge.md)

```sh
bean knowledge prepare 'Month boundaries' \
  "$ISSUE_A" "$NOTE_A" "$SHA_A" "$ISSUE_B" "$NOTE_B" "$SHA_B" > combined.md
```

The draft keeps the selected source order. It flattens whitespace for each excerpt and marks any excerpt shortened to fit the 8,192-byte draft budget with `…`. Each source citation stays complete. Prepare is a read-only operation. An owner can edit the result and publish it with the same source selectors.

## Publish a note from a work record

Use `bean work-note list ISSUE` to choose a receipt and `bean work-note open ISSUE NOTE_ID WORK_SHA256` to inspect the exact record. Prepare the Markdown to keep in the project, then publish it with the owner token. [Read work records](work-notes.md)

```sh
bean knowledge curate bounds 0 "$ISSUE" "$NOTE_ID" "$WORK_SHA256" < bounds.md
bean knowledge source bounds 1 "$NOTE_SHA256"
```

`curate` saves the editor's exact Markdown bytes and records the verified Issue, Run, Attempt, note ID and original SHA-256 in the same transaction. Use the `sha256` from the resulting receipt as `NOTE_SHA256`. The published version uses the same expected-version rule as `save`. If the response was lost, use `sources` with the intended version and the digest of the submitted Markdown to verify its origins before sending another request.

The owner can retrieve provenance for each curated version. The current main can retrieve provenance for exact versions already shared by owner-approved plans. `source` returns metadata. Use `work-note open` when an authorized reader needs the original work record. To give a worker the curated Markdown, select its published version in a plan and follow the existing approval path.

To cite several work records in one curated version, pass one `ISSUE NOTE_ID WORK_SHA256` group per record. A version can cite up to 16 distinct work notes from the bound project. The receipt's `sources` list follows the order in the command. All source checks and the Markdown save use one transaction.

```sh
bean knowledge curate bounds 1 "$ISSUE_A" "$NOTE_A" "$SHA_A" "$ISSUE_B" "$NOTE_B" "$SHA_B" < combined.md
bean knowledge sources bounds 2 "$COMBINED_SHA256"
```

Use the `sha256` from the multi-source receipt as `COMBINED_SHA256`. The `sources` command reads the full ordered list for any curated version. The `source` command and its receipt shape continue to serve versions with a single source.

Run `sh scripts/test-postgres.sh go test -race -count=1 -v -run '^Test(CuratedProjectMarkdownProvenance|ProjectMarkdownMultipleSources)$' ./cmd/bean` to exercise curation, same-byte versions, independent attempts, restart and the task read grant.

## Copy an exact excerpt to another project

Use the source project's owner configuration to export a selected note version. `START` and `END` are zero-based UTF-8 byte offsets with an exclusive end. The selected bytes must form nonblank UTF-8. Omit both offsets to export the complete version.

```sh
bean knowledge export bounds 2 "$SOURCE_SHA256" "$START" "$END" > excerpt.json
```

The export contains the chosen bytes in base64, the source project's persistent ID, the note receipt, and the selected range. Record `export_sha256` from the source export before transferring the file. It binds the origin and the selected bytes. The origin is the importing owner's attribution and can be checked against the pinned version in the source project.

Switch to the destination project's owner configuration. Provide the recorded export digest and the destination alias's expected version. `0` creates a new alias.

```sh
bean knowledge import date-bounds 0 "$EXPORT_SHA256" < excerpt.json
bean knowledge origin date-bounds 1 "$IMPORTED_SHA256"
bean knowledge read date-bounds 1 "$IMPORTED_SHA256" > imported.md
```

The import receipt's `sha256` identifies the selected bytes saved in the destination. `origin` returns the same receipt and `export_sha256` after restart or edits to the source. After a lost reply, compute the SHA-256 of the decoded `content`, use `origin` with the intended version and that SHA-256, then compare the returned `export_sha256` with the value recorded during export. This checks the selected origin even if a concurrent import used the same bytes. Import into the same project is refused, including a restored ledger with the same project ID. The transfer file contains project material and can be handled through the owner's existing private file exchange.

An imported version can be selected and approved like any other project note. The current main can read its origin after the exact version is shared in an approved single-note plan or pair. Readers use the destination's copy under its existing project permissions. Source credentials, later source versions, and other source bytes stay with the source project.

## Use a saved version in a coding task

As the owner, list the versions of a named note, inspect the desired bytes with `knowledge read`, and select its receipt when drafting. Saving a later version leaves the earlier draft, approval, and running task pinned to the selected bytes.

```sh
bean knowledge history notes
bean knowledge read notes 1 "$NOTE_SHA"
bean draft-code main --knowledge-version notes 1 "$NOTE_SHA"
bean show "$REV"
bean approve "$REV" "$PLAN_SHA"
```

Use the note digest from the history entry as `NOTE_SHA`. The draft returns the new `revision` and plan `sha256` for `REV` and `PLAN_SHA`. Add `--review-owner` after the note digest for a plan with main acceptance and owner review. A draft makes its selected note visible to the coordinator of this discussion. An owner approval is still required before dispatch.

`knowledge_source` on the plan, delivery inspection, and claim identifies the project Markdown alias, version, and byte digest. The approval selects the plan revision and its existing scope digest, which includes the note's content digest. The worker sees the source reference and reads content through the running attempt's budgeted knowledge tool. Replacing the active approval retires the old attempt's read grant. Use `knowledge-open REV NOTE_SHA` as owner or main to reopen an approved historical snapshot. Existing inline notes retain their previous scope digests and have no project Markdown source.

The owner can read the full library and history and select any saved version that meets the task note rules. The main coordinator can discover and explicitly reuse exact sources already shared through owner-approved plans. Another alias or version requires its own selection, even if it contains the same bytes.

After restarting the service, an existing authorized running attempt can read its original note. For a checked replacement, use [`bean resume-code RUN NEXT_ATTEMPT`](ba-06.md#用真实编程会话执行已预约的尝试) after the owner records that the previous worker stopped. The replacement reads the originally approved version on the same Run through the same budgeted tool, even if the owner has saved a newer version. Approval must still be active. The command returns the alias, version, and digest in `knowledge_source` alongside the delivery and leaves review and acceptance to the designated roles.

| HTTP request | Result |
|---|---|
| `GET /v1/threads/ledger/project-markdown/notes/history` | Owner receives `versions` containing up to 32 receipts, newest first. An empty history returns an empty array. If `next_before` is present, pass it as `?before=N` or run `bean knowledge history notes N`. |
| `POST /v1/threads/ledger/project-markdown/notes/1/SHA/draft` with `{"acceptor":"main"}` | Creates a draft and records its source in one transaction. The optional `reviewer` value is `owner`. A successful call returns HTTP 201. Each successful POST creates a revision. After a lost reply, check the existing draft before resubmitting. |

For an owner, an unknown version or mismatched digest returns `not_found`. A main request for an unshared selection, a worker request, or a mismatched project binding returns `scope_denied`. A missing project host returns `execution_unavailable`. Markdown that contains control characters disallowed in a task note returns `invalid_request`; failed requests leave the plan version unchanged.

Run `sh scripts/test-postgres.sh go test -count=1 -v -run 'TestProjectMemory|TestResumeCodeWithPinnedProjectNote|TestColdRestoreFixture' ./cmd/bean` for the T15 project-note workflow, attempt isolation, checked replacement, and cold restore on the original bound project root. The replacement test runs on Linux with Python 3 as a fixed worker. It exercises the real Bean CLI and PostgreSQL with synthetic notes and Go source. [AW development acceptance matrix](references/aw-v1.3/aw-v1-development.md)
