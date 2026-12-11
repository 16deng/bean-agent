//go:build !linux && !darwin

package workspace

import "errors"

func lock(string, bool) (func(), error) {
	return nil, errors.New("the workspace requires Linux or macOS")
}
