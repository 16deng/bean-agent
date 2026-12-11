//go:build linux

package mux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/project"
)

func showWorkflowPlan(ctx context.Context, dir string, revision int, output io.Writer, openClient func() (client.Client, error)) error {
	binding, bound, err := project.RepositoryBinding(ctx, dir)
	if err != nil {
		return fmt.Errorf("read project binding: %w", err)
	}
	if !bound {
		return errors.New("the control view requires a registered BeanAgent project")
	}
	if openClient == nil {
		return errors.New("the control view requires a configured client")
	}
	control, err := openClient()
	if err != nil {
		return err
	}
	addr, err := netip.ParseAddrPort(control.Addr)
	if err != nil || addr.Port() == 0 || addr.Addr().Zone() != "" || !addr.Addr().IsLoopback() {
		return errors.New("the control view requires a numeric loopback address and port")
	}
	// The Git marker selects the project. Credentials can only go to the
	// separately configured control address, which must match the binding.
	if binding.ControlAddr != control.Addr {
		return errors.New("the bound project and configured control addresses differ")
	}
	plan, err := control.WorkflowPlan(ctx, binding.ProjectID, revision)
	if err != nil {
		return err
	}
	if plan.Status != "approved" {
		return fmt.Errorf("the delivery view requires the current approved plan; revision %d is %s", revision, plan.Status)
	}

	var view strings.Builder
	fmt.Fprintf(&view, "Project %s\nApproved plan %d · %s\nBase %s\n", plan.ProjectID, plan.Revision, plan.Digest, plan.Spec.BaseCommit)
	for _, issue := range plan.Spec.Issues {
		fmt.Fprintf(&view, "  %s  %s\n", issue.IssueKey, issue.Title)
	}
	view.WriteString("Read-only control view\n")
	_, err = io.WriteString(output, view.String())
	return err
}
