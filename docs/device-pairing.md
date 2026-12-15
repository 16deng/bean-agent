# Pair a ledger worker

The owner selects the device explicitly. SSH access, a device's claimed role, and existing worker tokens do not authorize pairing. A paired identity is a worker for the `ledger` thread, not an assignment to a particular run. Existing owner, main, and configured legacy worker credentials continue to work on their existing routes.

1. With the owner credential in `BEAN_TOKEN` and the owner's loopback control address in `BEAN_ADDR` if needed, run `bean devices pair DEVICE [TTL]`. TTL is in seconds: zero or omitted means 300, otherwise use 1–300. The JSON printed to stdout is deliberately a **private pairing envelope**, not a receipt for logs. Deliver it sealed over an authenticated private channel, directly into the selected worker command's stdin. Do not paste it into argv, environment variables, shell history, chats, logs, or terminal transcripts. If using a trusted SSH transport, verify the peer host key and arrange for the worker's control endpoint to be available on its local loopback.
2. On the worker, run `bean worker pair --url http://127.0.0.1:8389 --state NEW_DIRECTORY` with that envelope on stdin. This command does not use `BEAN_TOKEN` or `BEAN_ADDR`. Supply a bare numeric loopback HTTP origin with explicit port; the client connects directly without a proxy or following redirects. Do not expose this HTTP service on a non-loopback interface. The worker checks the returned ledger, selected device, and original generation, saves the generation with its private identity, and prints only device, thread, and state-file path. Pairing does not start a worker or configure restart behavior.
3. Keep the original device name and `generation` from issuance for revocation. The generation is a nonsecret identifier, not a credential; do not log the full envelope to retain it. Run `bean devices revoke DEVICE GENERATION` with the owner credential. This invalidates the pending code or revokes the active ticket for that exact generation. Repeating the same command does not affect a newer invite or ticket. Requests authorized before revocation may finish. Revoke the active generation before re-pairing; each issuance gets a fresh generation and replaces any earlier unused code for that device.

## State and recovery

Choose a previously nonexistent directory under an existing, trusted parent that other users cannot rename or modify. Use a local filesystem that supports hard links and directory sync. Bean creates the state directory with mode `0700`, reserves a private `0600` temporary file, and syncs the new directory and its parent before redeeming. After redemption it writes and syncs the identity file, publishes it atomically by a no-replace hard link to `worker.json`, removes the temporary name, and syncs the state directory before reporting success. The file contains the worker ticket and must remain private. No existing state is overwritten. Ordinary failures trigger best-effort removal of only the newly created entries, without recursive cleanup. A crash or filesystem failure can leave a directory, temporary file, or final identity; inspect privately and do not reuse an uncertain directory. If stdout fails after the file is committed, the private identity remains saved.

A failure before any redeem request is sent does not consume the code. Invalid, expired, used, or revoked codes all get HTTP 401 at redemption. If the request might have reached the service but success was lost, the response failed validation, or saving the ticket failed, the server may already have consumed the code and created an active identity. It cannot replay the ticket. Have the owner revoke the original device and generation, issue a new code, and use a new state directory. If owner-side issuance output was lost before delivery, a replacement issuance invalidates the earlier unused code. Both secret-bearing HTTP success responses are marked `no-store`.

Tickets use `Authorization: Device <ticket>` only and are checked against active identities on each request. Revoked or unknown tickets get 401, while a valid ticket on a management route gets 403. Non-owner management attempts get 403. A well-formed generation that was not issued for the revoked device gets 404, and issuance for an active identity gets 409. A paired worker can claim work, start it with the expected input SHA, and report and replay an attempt result using its ticket alone. The existing run and attempt checks still apply.

## Admit a local offline V2 worker

Ordinary `bean serve` keeps V2 discovery and claims closed. On a trusted Linux machine, use `bean init` and the private pairing flow above first. Keep the registered control address (the actual listener port, not port zero), database and server credentials unchanged when restarting. Only select a trusted repository and private state directory on that same host. Never copy a remote ticket into this flow.

```sh
bean serve --repo "$ROOT" --project "$PROJECT" --local-execute "$STATE" developer
```

In a second terminal, with the same local pairing and the original numeric loopback URL, inspect the approved queue.

```sh
bean worker eligible-runs --url "$URL" --state "$STATE" --project "$PROJECT" \
  --harness command --role developer --kind execute
```

Use the role on the approved task. For a separate reviewer, add `--local-review "$REVIEW_STATE" "$REVIEW_ROLE"` to the server command, or use it alone in place of the execution grant. Pair the reviewer under a distinct device name. A grant covers the selected role and kind in **one project** for that device generation. Revocation takes effect on subsequent requests. A replacement pairing requires explicit enrollment on restart.

The service checks the repository binding, registration and live paired identity, then runs a private startup probe with system `/usr/bin/bwrap`. A failed enrollment or isolation check stops startup. No project command is executed by the probe. The service authorizes only the local `command` profile. Discovery neither assigns nor runs work. The worker must apply the same isolation at invocation, use only approved inputs and stop if isolation fails. This is a local trust boundary. It cannot attest a remote process, protect an exported ticket or authorize an external model.

## Verification status

The CLI test starts the owner and worker commands in separate processes with real PostgreSQL and HTTP. The store test covers concurrent redemption, expired and superseded invitations, revocation, re-pairing, and migrations on an existing ledger.
