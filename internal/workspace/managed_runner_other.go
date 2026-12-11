//go:build !linux && !darwin

package workspace

import (
	"context"
	"errors"
)

var errManagedRunnerUnsupported = errors.New("the workspace background runner requires Linux or macOS")

func (s Store) startManagedRunner() (<-chan error, error) {
	return nil, errManagedRunnerUnsupported
}

func (s Store) runManaged(context.Context) error { return errManagedRunnerUnsupported }
