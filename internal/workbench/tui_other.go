//go:build !linux && !darwin

package workbench

import (
	"errors"

	"github.com/16deng/bean-agent/internal/client"
)

func TUI(client.Client) error {
	return errors.New("bean tui requires Linux or Darwin")
}
