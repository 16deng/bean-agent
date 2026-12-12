package main

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/16deng/bean-agent/internal/workerengine"
	"github.com/16deng/bean-agent/internal/workspace"
)

const localWorkerUsage = "usage: bean serve [--repo ROOT --project PROJECT {--local-execute STATE ROLE | --local-review STATE ROLE} ...]"

func validLocalWorkers(args []string) bool {
	if len(args) == 0 {
		return true
	}
	if (len(args) != 7 && len(args) != 10) || args[0] != "--repo" || args[1] == "" || args[2] != "--project" || !domain.ValidProjectID(args[3]) {
		return false
	}
	for a := args[4:]; len(a) > 0; a = a[3:] {
		if (a[0] != "--local-execute" && a[0] != "--local-review") || a[1] == "" || !domain.ValidRequestKey(a[2]) {
			return false
		}
	}
	return len(args) == 7 || args[4] != args[7]
}

// Only the service operator can enroll a colocated command worker. The scope
// passed to the policy is rebuilt from the authenticated lifecycle on every
// request. Never retain the ticket or run a process under the store's locks.
func localWorkflowAdmission(ctx context.Context, s *postgres.Store, addr string, args []string) (func(domain.WorkflowClaimScope) bool, error) {
	if len(args) == 0 {
		return nil, nil
	}
	_, binding, err := project.ReadRepositoryBinding(ctx, args[1])
	if err != nil || binding.ControlAddr != addr || binding.ProjectID != args[3] {
		return nil, errors.New("local worker requires this control address and the bound project")
	}
	registered, err := s.Project(ctx, binding.ProjectID)
	if err != nil || registered.ID != binding.ProjectID || registered.InitialCommit != binding.InitialCommit || registered.CreatedBy != "owner" {
		return nil, errors.New("local worker project registration does not match")
	}
	var grants []domain.WorkflowClaimScope
	for a := args[4:]; len(a) > 0; a = a[3:] {
		kind := strings.TrimPrefix(a[0], "--local-")
		session, err := workerengine.LoadSession(a[1])
		if err != nil || s.CheckWorkflowDevice(ctx, session) != nil {
			return nil, errors.New("local worker requires an active paired device and generation")
		}
		if len(grants) > 0 && session.Device == grants[0].Device {
			return nil, errors.New("execution and review need distinct devices")
		}
		grants = append(grants, domain.WorkflowClaimScope{
			ProjectID: binding.ProjectID, Device: session.Device, Generation: session.Generation,
			Harness: "command", Role: a[2], Kind: kind,
		})
	}
	if err := workspace.ProbeWorkflowCommand(ctx); err != nil {
		return nil, err
	}
	return func(scope domain.WorkflowClaimScope) bool { return slices.Contains(grants, scope) }, nil
}
