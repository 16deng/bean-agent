//go:build !linux && !darwin

// Package terminal provides explicit human foreground operations. It never sends
// task text or model output as terminal input.
package terminal

import "fmt"

func Shell() error {
	return fmt.Errorf("bean shell is unsupported on this platform")
}
