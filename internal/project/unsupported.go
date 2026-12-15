//go:build !linux && !darwin

package project

import (
	"context"

	"github.com/16deng/bean-agent/internal/domain"
)

type Host struct{}

func (h *Host) Identity() string { return "" }

func Open(string) (*Host, error)                                { return nil, domain.Unavailable }
func (h *Host) Close() error                                    { return nil }
func (h *Host) Read(string) ([]byte, error)                     { return nil, domain.Unavailable }
func (h *Host) Publish(string, []byte) error                    { return domain.Unavailable }
func (h *Host) PublishCheckpoint(string, []byte) error          { return domain.Unavailable }
func (h *Host) RemoveCopy(string, []byte) error                 { return domain.Unavailable }
func (h *Host) SaveCopy(string, []byte) error                   { return domain.Unavailable }
func (h *Host) SaveWorkflowCopy(string, []byte) error           { return domain.Unavailable }
func (h *Host) ReadWorkflowCopy(string, string) ([]byte, error) { return nil, domain.Unavailable }
func (h *Host) RemoveWorkflowCopy(string, []byte) error         { return domain.Unavailable }

func RegisterRepository(context.Context, string, string, string, Registry) (domain.Project, error) {
	return domain.Project{}, domain.Unavailable
}
func WithGitWorktreeRegistration(context.Context, string, func() error) error {
	return domain.Unavailable
}

func ReadRepositoryBinding(context.Context, string) (string, domain.ProjectBinding, error) {
	return "", domain.ProjectBinding{}, domain.Unavailable
}
func WorkflowPatchPaths(context.Context, string) ([]string, error) {
	return nil, domain.Unavailable
}
func CombineWorkflowPatches(context.Context, string, string, []WorkflowPatchInput) (WorkflowCombinedPatch, error) {
	return WorkflowCombinedPatch{}, domain.Unavailable
}
func WithWorkflowBase(context.Context, string, string, func(string) error) error {
	return domain.Unavailable
}
func WithWorkflowCombinedCheckout(context.Context, string, string, []WorkflowPatchInput, func(string) error) (WorkflowCombinedPatch, error) {
	return WorkflowCombinedPatch{}, domain.Unavailable
}
func (h *Host) ReadCopy(string) ([]byte, error) { return nil, domain.Unavailable }
