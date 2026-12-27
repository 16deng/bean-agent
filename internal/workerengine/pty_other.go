//go:build !linux

package workerengine

import (
	"context"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func runWorkflowPTY(context.Context, client.DeviceClient, string, domain.WorkflowStartRequest, string, string, domain.WorkflowExecuteManifest, []domain.WorkflowUpstreamPatch, []string, ...string) (domain.WorkflowDeliveryEvidence, error) {
	return domain.WorkflowDeliveryEvidence{}, domain.Unavailable
}
