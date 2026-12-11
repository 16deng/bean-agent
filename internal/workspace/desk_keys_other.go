//go:build !linux && !darwin

package workspace

func waitForDeskEscapeByte(fd int) (bool, error) {
	return true, nil
}
