//go:build linux || darwin

package workerengine

import "testing"

func TestOnceStateLock(t *testing.T) {
	state := t.TempDir()
	release, err := lockWorkerState(state)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := lockWorkerState(state); err == nil {
		second()
		t.Fatal("another invocation acquired the same paired state")
	}
	release()
	again, err := lockWorkerState(state)
	if err != nil {
		t.Fatal(err)
	}
	again()
}
