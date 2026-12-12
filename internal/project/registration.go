package project

import (
	"context"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
)

const BindingFile = "bean-project.json"

// ErrUnregisteredProject means a Git repository was found and its binding
// marker was absent. Pending or unreadable bindings are not unregistered.
var ErrUnregisteredProject = errors.New("git project is not registered; run bean init first")

// Registry supplies the owner control operations for repository registration.
type Registry interface {
	RegisterProject(context.Context, domain.ProjectRegistration) (domain.Project, error)
	ProjectRegistrationReceipt(context.Context, string) (domain.Project, error)
}
