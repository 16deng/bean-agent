//go:build !linux && !darwin

package workerengine

func lockWorkerState(string) (func(), error) { return nil, errWorkerSession }
