package live

import "context"

type workerProgress struct {
	started, done  chan struct{}
	followupCtx    context.Context
	cancelFollowup context.CancelCauseFunc
	// The worker writes these once, before closing done.
	native Native
	err    error
}

func newWorkerProgress(ctx context.Context) *workerProgress {
	fg, cancel := context.WithCancelCause(ctx)
	return &workerProgress{started: make(chan struct{}), done: make(chan struct{}), followupCtx: fg, cancelFollowup: cancel}
}

func (w *workerProgress) finish(id Native, err error) {
	w.native, w.err = id, err
	if err != nil {
		// A terminal may already be waiting for the user's next line.
		w.cancelFollowup(err)
	}
	close(w.done)
}

func (w *workerProgress) followup(waitForStart bool, ask func(context.Context, bool) (string, error)) (string, error) {
	if waitForStart {
		select {
		case <-w.started:
		case <-w.done:
		case <-w.followupCtx.Done():
			return "", context.Cause(w.followupCtx)
		}
	}
	finished := false
	select {
	case <-w.done:
		finished = true
	default:
	}
	if err := context.Cause(w.followupCtx); err != nil {
		return "", err
	}
	reply, err := ask(w.followupCtx, finished)
	if cause := context.Cause(w.followupCtx); cause != nil {
		return "", cause
	}
	return reply, err
}

func (w *workerProgress) wait(ctx context.Context) (Native, error) {
	select {
	case <-w.done:
		return w.native, w.err
	case <-ctx.Done():
		return Native{}, ctx.Err()
	}
}
