package workerengine

import (
	"context"
	"reflect"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

// ExecuteInputs holds one running attempt's approved scope and dependency order.
type ExecuteInputs struct {
	Manifest        domain.WorkflowExecuteManifest
	UpstreamPatches []domain.WorkflowUpstreamPatch
}

// PrepareExecuteInputs rechecks the same Device authorization and frozen scope
// after downloading patches. An attempt without dependencies needs only one read.
func PrepareExecuteInputs(ctx context.Context, device client.DeviceClient, projectID string, request domain.WorkflowStartRequest) (ExecuteInputs, error) {
	manifest, err := device.ReadWorkflowExecuteManifest(ctx, projectID, request)
	if err != nil {
		return ExecuteInputs{}, err
	}
	if len(manifest.UpstreamDeliveries) == 0 {
		return ExecuteInputs{Manifest: manifest, UpstreamPatches: []domain.WorkflowUpstreamPatch{}}, nil
	}
	patches, err := device.ReadWorkflowExecuteUpstreamPatches(ctx, projectID, request)
	if err != nil {
		return ExecuteInputs{}, err
	}
	// The service orders the transitive closure. Match every direct pin by
	// issue, delivery and digest without assuming the manifest is in that order.
	missing := make(map[domain.WorkflowUpstreamDelivery]bool, len(manifest.UpstreamDeliveries))
	for _, pin := range manifest.UpstreamDeliveries {
		missing[pin] = true
	}
	for _, patch := range patches {
		if patch.IssueKey == manifest.IssueKey {
			return ExecuteInputs{}, domain.BadArtifact
		}
		delete(missing, patch.WorkflowUpstreamDelivery)
	}
	if len(missing) != 0 {
		return ExecuteInputs{}, domain.BadArtifact
	}
	current, err := device.ReadWorkflowExecuteManifest(ctx, projectID, request)
	if err != nil {
		return ExecuteInputs{}, err
	}
	if !reflect.DeepEqual(current, manifest) {
		return ExecuteInputs{}, domain.BadArtifact
	}
	return ExecuteInputs{Manifest: manifest, UpstreamPatches: patches}, nil
}
