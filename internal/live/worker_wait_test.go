package live

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

func TestInteractiveFollowupDuringWorkerStartup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorkerProgress(t.Context())
		allowStartup := make(chan struct{})
		go func() {
			<-allowStartup
			close(w.started)
			w.finish(Native{ID: "worker"}, nil)
		}()
		reply, err := w.followup(false, func(_ context.Context, finished bool) (string, error) {
			if finished {
				t.Fatal("reported completion before startup")
			}
			return "foreground answer", nil
		})
		if err != nil || reply != "foreground answer" {
			t.Fatal(reply, err)
		}
		// The user has their answer. Final inspection must still wait for work.
		result := make(chan Native, 1)
		go func() {
			id, err := w.wait(t.Context())
			if err != nil {
				t.Error("waiting for the worker failed", err)
			}
			result <- id
		}()
		synctest.Wait()
		select {
		case <-result:
			t.Fatal("worker returned before startup was released")
		default:
		}
		close(allowStartup)
		if id := <-result; id.ID != "worker" {
			t.Fatal("lost completed worker", id)
		}
	})
}

func TestScriptedFollowupWaitsForWorkerStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorkerProgress(t.Context())
		asked := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			_, err := w.followup(true, func(_ context.Context, finished bool) (string, error) {
				close(asked)
				if finished {
					return "", errors.New("worker should still be running")
				}
				return "42", nil
			})
			done <- err
		}()
		synctest.Wait()
		select {
		case <-asked:
			t.Fatal("scripted question preceded worker startup")
		default:
		}
		close(w.started)
		<-asked
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestEarlyWorkerCompletionIsPreserved(t *testing.T) {
	for _, hold := range []bool{false, true} {
		for _, workerErr := range []error{nil, errors.New("worker failed")} {
			w := newWorkerProgress(t.Context())
			close(w.started)
			w.finish(Native{ID: "early"}, workerErr)
			reply, err := w.followup(hold, func(_ context.Context, finished bool) (string, error) {
				if !finished || workerErr != nil {
					t.Fatal("unexpected follow-up after worker completion", finished, workerErr)
				}
				return "answer", nil
			})
			if err != workerErr || (workerErr == nil && reply != "answer") {
				t.Fatal(reply, err)
			}
			if id, err := w.wait(t.Context()); id.ID != "early" || err != workerErr {
				t.Fatal("lost worker result", id, err)
			}
		}
	}
}

func TestStartupFailureInterruptsPendingInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorkerProgress(t.Context())
		waitingForInput := make(chan struct{})
		failed := errors.New("worker startup failed")
		go func() {
			<-waitingForInput
			w.finish(Native{}, failed)
		}()
		_, err := w.followup(false, func(ctx context.Context, _ bool) (string, error) {
			close(waitingForInput)
			<-ctx.Done() // No terminal input arrives.
			return "", ctx.Err()
		})
		if err != failed {
			t.Fatal("lost original worker failure", err)
		}
	})
}

func TestCanceledScriptedStartupDoesNotPrompt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		w := newWorkerProgress(ctx)
		done := make(chan error, 1)
		go func() {
			_, err := w.followup(true, func(context.Context, bool) (string, error) {
				return "", errors.New("prompted after cancellation")
			})
			done <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-done; err != context.Canceled {
			t.Fatal(err)
		}
	})
}
