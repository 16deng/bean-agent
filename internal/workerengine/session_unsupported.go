//go:build !linux && !darwin

package workerengine

import (
	"path/filepath"

	"github.com/16deng/bean-agent/internal/domain"
)

func StateDir(path string) string { return filepath.Clean(path) }

func LoadSession(string) (domain.DeviceSession, error) {
	return domain.DeviceSession{}, errWorkerSession
}
