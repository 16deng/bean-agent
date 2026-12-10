package live

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestEarlyWorkerCompletionIsConsumedOnce(t *testing.T) {
	for _, workerErr := range []error{nil, errors.New("worker failed")} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		started := make(chan struct{})
		close(started)
		done := make(chan workerResult, 1)
		done <- workerResult{Native{ID: "worker"}, workerErr}
		early, e := awaitStart(ctx, started, done)
		if early == nil || e != workerErr {
			t.Fatal("lost early result", e)
		}
		got, e := awaitResult(ctx, early, done)
		cancel()
		if got.id.ID != "worker" || e != workerErr {
			t.Fatal("waited again for a completed worker", e)
		}
	}
}
func TestWorkerStartsBeforeFinishing(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	started := make(chan struct{})
	close(started)
	done := make(chan workerResult, 1)
	early, e := awaitStart(ctx, started, done)
	if e != nil || early != nil {
		t.Fatal(early, e)
	}
	done <- workerResult{id: Native{ID: "late"}}
	got, e := awaitResult(ctx, early, done)
	if e != nil || got.id.ID != "late" {
		t.Fatal(got, e)
	}
}
