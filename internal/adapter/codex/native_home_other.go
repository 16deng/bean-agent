//go:build !linux

package codex

import "errors"

func lockNativeHome(string, bool) (func(), error) {
	return nil, errors.New("persistent Codex threads require the verified Linux isolation profile")
}
