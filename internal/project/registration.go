package project

import (
	"context"

	"github.com/16deng/bean-agent/internal/domain"
)

const BindingFile = "bean-project.json"

// Registry supplies the owner control operations for repository registration.
type Registry interface {
	RegisterProject(context.Context, domain.ProjectRegistration) (domain.Project, error)
	ProjectRegistrationReceipt(context.Context, string) (domain.Project, error)
}
