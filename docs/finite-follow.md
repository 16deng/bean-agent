# Finite follow-up

The owner approves a plan containing the optional `verify_delivered_once_300s` policy and explicitly selects one Run under that revision. A current, persisted main term can claim the check after the selected Run records a delivery. The local observer must supply a recent sample for the same term with idle state and no draft, queued input, human activity, or pause. The service stores one receipt for the revision and replays that receipt without repeating the check. An unconfirmed attempt in the revision blocks a new check.

The verified artifact is the candidate bytes already held by the service. The receipt records their digest, the original Run and Attempt, and the term and observer that allowed the verification.

The service defaults to an unavailable observer. The once-only verification test uses an in-process fixture observer and a bounded consumer. Its fixture supplies the idle and input flags and exercises the real claim transaction against disposable PostgreSQL.

After owner selection, the current coordinator can run `bean follow-watch REV RUN EPOCH` with its normal `BEAN_TOKEN`. The command scans the durable discussion feed for the selected Run's `delivered` event and requests the existing verification. This event records persisted candidate bytes before publication or sign-off. The command retries lost responses and waits for a qualifying observation within a five-minute deadline. Control also checks the approved plan's independent deadline.

While the same main term remains current, restart the command with the same arguments to recover an existing receipt. After a handoff, use the new coordinator's credential and epoch. Subsequent development tasks use their own dispatch and approval path.

```sh
sh scripts/test-postgres.sh go test -race -count=1 -v -run '^TestFiniteFollowPostgres$' ./cmd/bean
```

## Observe the local main bridge

On Linux, set the same `BEAN_FOLLOW_SOCKET` in `bean serve` and the local `bean mcp` process. Use a dedicated abstract Unix socket name such as `@bean-follow-ledger`. Set the bridge's normal `BEAN_TOKEN` to the current main credential from an owner-recorded handoff. After writing a successful MCP `initialize` response, the bridge starts local probes. Both peers require the same Unix user. They prove possession of the term credential with HMAC-SHA256 over both challenges and kernel PIDs, using separate control and bridge proof labels. Only challenges and these connection-bound proofs travel on the socket. The service takes the peer PID from the kernel and resolves the persisted main term itself.

Run `bean follow-presence` as owner or current main. `connected` means a local peer recently proved possession of the current term credential. The response includes that term, `local-runtime-socket`, the peer PID, and an observation timestamp. A missing, expired, or old-term connection returns `unavailable`. Observations live in memory. A closed MCP stream, missed challenge, control restart, or handoff retires the previous observation. Restart the bridge to attach to the running service after a disconnect or restart.

The connection reports unknown activity. A ready handshake or living process supplies connection evidence. Idle state, queued input, and human takeover require signals from the terminal lifecycle before production can issue a fresh follow receipt. This local source keeps the verification gate closed while those signals are unknown. An existing receipt can still be replayed by the authorized current main. Observation age is bounded by elapsed time and checked against wall time, so a wall-clock rollback cannot revive an expired sample.

```sh
sh scripts/test-postgres.sh go test -race -count=1 -v -run '^(TestProductionFollowPresenceCLI|TestFiniteFollowPostgres)$' ./cmd/bean
go test -race -count=1 -v -run '^TestFollowObservationClockChanges$' ./internal/store/postgres
go test -race -count=1 -v ./internal/followlocal
```

The local test runs the production service and real CLI with PostgreSQL, and uses a fixed report worker. The clock test supplies simulated times. Real-model activity and automatic dispatch have their own acceptance paths.
