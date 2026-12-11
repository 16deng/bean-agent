# Finite follow-up

The owner approves a plan containing the optional `verify_delivered_once_300s` policy and explicitly selects one Run under that revision. A current, persisted main term can claim the check after the selected Run records a delivery. The local observer must supply a recent sample for the same term with idle state and no draft, queued input, human activity, or pause. The service stores one receipt for the revision and replays that receipt without repeating the check. An unconfirmed attempt in the revision blocks a new check.

The verified artifact is the candidate bytes already held by the service. The receipt records their digest, the original Run and Attempt, and the term and observer that allowed the verification.

The standard service starts with no observer. A local adapter can be supplied to `control.NewWithFollowObserver`. The adapter must acquire fresh observations from its bound main term and invalidate them at disconnect. The simulation uses an in-process fixture observer and a bounded consumer. Run it against disposable PostgreSQL.

After owner selection, the current coordinator can run `bean follow-watch REV RUN EPOCH` with its normal `BEAN_TOKEN`. The command scans the durable discussion feed for the selected Run's delivery and requests the existing verification. It retries lost responses and waits for a qualifying observation within a five-minute command deadline. Control still checks the approved plan's independent deadline. Restart the command with the same arguments to recover an existing receipt. Verification reads the delivered candidate; subsequent development tasks have their own dispatch and approval path.

```sh
sh scripts/test-postgres.sh go test -race -count=1 -v -run '^TestFiniteFollowPostgres$' ./cmd/bean
```
