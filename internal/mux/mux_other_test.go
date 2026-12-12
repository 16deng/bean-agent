//go:build !linux

package mux

import (
	"strings"
	"testing"
)

func TestMuxCommandUnsupportedOnNonLinux(t *testing.T) {
	err := Command(nil, nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "requires Linux") {
		t.Fatalf("Command on non-Linux = %v, want requires Linux", err)
	}
}
