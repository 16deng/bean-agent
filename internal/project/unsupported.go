//go:build !linux && !darwin

package project

import (
	"context"

	"github.com/16deng/bean-agent/internal/domain"
)

func ReadRepositoryBinding(context.Context, string) (domain.ProjectBinding, error) {
	return domain.ProjectBinding{}, domain.Unavailable
}

type Host struct{}

func (h *Host) Identity() string { return "" }

func Open(string) (*Host, error)                       { return nil, domain.Unavailable }
func (h *Host) Close() error                           { return nil }
func (h *Host) Read(string) ([]byte, error)            { return nil, domain.Unavailable }
func (h *Host) Publish(string, []byte) error           { return domain.Unavailable }
func (h *Host) PublishCheckpoint(string, []byte) error { return domain.Unavailable }
func (h *Host) RemoveCopy(string, []byte) error        { return domain.Unavailable }
func (h *Host) SaveCopy(string, []byte) error          { return domain.Unavailable }

func RegisterRepository(context.Context, string, string, string, Registry) (domain.Project, error) {
	return domain.Project{}, domain.Unavailable
}
func (h *Host) ReadCopy(string) ([]byte, error) { return nil, domain.Unavailable }
