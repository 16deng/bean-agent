package live

import "context"

// A fast worker can finish before the first foreground reply. Preserve its
// result for inspection and signing, even when both signals are already ready.
func awaitStart(ctx context.Context, started <-chan struct{}, done <-chan workerResult) (*workerResult, error) {
	select {
	case r := <-done:
		return &r, r.err
	default:
	}
	select {
	case r := <-done:
		return &r, r.err
	case <-started:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func awaitResult(ctx context.Context, early *workerResult, done <-chan workerResult) (workerResult, error) {
	if early != nil {
		return *early, early.err
	}
	select {
	case r := <-done:
		return r, r.err
	case <-ctx.Done():
		return workerResult{}, ctx.Err()
	}
}
