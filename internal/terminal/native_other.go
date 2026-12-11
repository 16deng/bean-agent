//go:build !linux && !darwin

package terminal

import "errors"

func NativeHandshake() error {
	return errors.New("bean native-handshake is supported only on Linux and Darwin")
}

func RunNative(_ []string, _ func() error, _ func(int), _ func(int)) (int, error) {
	return 0, errors.New("bean native-run is supported only on Linux and Darwin")
}
