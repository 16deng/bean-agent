//go:build !linux && !darwin

package workspace

import "os"

func watchDeskResize() (<-chan os.Signal, func()) {
	return nil, func() {}
}
