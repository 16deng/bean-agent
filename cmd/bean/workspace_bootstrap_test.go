//go:build linux || darwin

package main

import "testing"

func TestWorkspaceBootstrapPTY(t *testing.T) {
	testWorkspaceDecisionPTY(t, "test-workspace-bootstrap.py")
}
