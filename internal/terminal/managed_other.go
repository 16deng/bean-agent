//go:build !linux

package terminal

import "errors"

func ManagedTerminal(_ []string) (int, error) {
	return 0, errors.New("bean terminal is available on Linux")
}
