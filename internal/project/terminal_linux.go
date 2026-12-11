package project

import "fmt"

// TerminalDirectory references the open, bound directory through the fork.
// The service keeps the Host open until the managed terminal has stopped.
func (h *Host) TerminalDirectory() string {
	return fmt.Sprintf("/proc/self/fd/%d", h.root.Fd())
}
