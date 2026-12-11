//go:build !linux && !darwin

package workerengine

import "github.com/16deng/bean-agent/internal/domain"

func LoadSession(string) (domain.DeviceSession, error) {
	return domain.DeviceSession{}, errWorkerSession
}
