# Work notes on an Issue

After starting a task, its local worker can append the observations worth handing back to the discussion. Use the Run, Attempt and input SHA-256 from its claim. Choose a request key and send UTF-8 Markdown of at most 8,192 bytes from stdin.

```sh
bean work-note append RUN ATTEMPT INPUT_SHA256 trial-findings < findings.md
```

The receipt carries the Issue, Run, Attempt, note ID and Markdown SHA-256. A repeat with the same key and exact Markdown on the still-running attempt returns the original receipt. The service records a single `work.note_added` event. Its stored record links to the note ID, and the discussion feed exposes the Run ID. A different note for an existing key is rejected. To add another observation, use a fresh key. The worker needs its Bearer credential and an active, started attempt. Device tickets have their own scope and cannot append through this command.

The current main session or owner can list notes on that Issue, then open one receipt by ID and digest. The listing carries metadata and a `next_after` cursor. When `more_notes` is true, pass the cursor to continue. The open command writes the exact Markdown to stdout.

```sh
bean work-note list ISSUE
bean work-note open ISSUE NOTE_ID SHA256
```

The record stays attached to its original attempt after restart or main-session handoff. The owner can publish edited Markdown in the project library with one or more exact work records as its sources. [Publish a note from a work record](project-markdown.md#publish-a-note-from-a-work-record)

For an owner-accepted V2 workflow delivery, read the exact work note with `bean work-note accepted PROJECT DELIVERY SHA256`. It writes the checked body bytes to stdout and does not accept, publish, or import a note. [Accepted work-note read](v2-accepted-work-note-read.md)
