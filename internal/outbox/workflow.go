package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

type WorkflowKey struct {
	ProjectID string
	RunID     string
	Attempt   int
}

func (k WorkflowKey) dir() (string, error) {
	if !domain.ValidProjectID(k.ProjectID) || !domain.ValidRequestKey(k.RunID) || k.Attempt < 1 || k.Attempt > math.MaxInt32 {
		return "", domain.Invalid
	}
	return fmt.Sprintf("pending-workflow/%s/%s/attempt-%d", k.ProjectID, k.RunID, k.Attempt), nil
}

type workflowCopyStore interface {
	SaveWorkflowCopy(path string, data []byte) error
	ReadWorkflowCopy(path, digest string) ([]byte, error)
	RemoveWorkflowCopy(path string, expected []byte) error
}

// SaveWorkflowCompletion makes the exact V2 request durable before transmission.
func (b *Box) SaveWorkflowCompletion(completion domain.WorkflowExecuteCompletion) (WorkflowKey, error) {
	_, _, digest, err := completion.Digests()
	if err != nil {
		return WorkflowKey{}, err
	}
	return b.saveWorkflow(WorkflowKey{completion.ProjectID, completion.RunID, completion.Attempt}, digest, completion)
}

// SaveWorkflowReviewCompletion seals the decision and its exact delivery target
// under the same one-payload-per-attempt rule as execution.
func (b *Box) SaveWorkflowReviewCompletion(completion domain.WorkflowReviewCompletion) (WorkflowKey, error) {
	digest, err := completion.Digest()
	if err != nil {
		return WorkflowKey{}, err
	}
	return b.saveWorkflow(WorkflowKey{completion.ProjectID, completion.RunID, completion.Attempt}, digest, completion)
}

func (b *Box) saveWorkflow(key WorkflowKey, digest string, completion any) (WorkflowKey, error) {
	dir, err := key.dir()
	if err != nil {
		return WorkflowKey{}, err
	}
	payload, err := json.Marshal(completion)
	if err != nil {
		return WorkflowKey{}, err
	}
	copies, ok := b.files.(workflowCopyStore)
	if !ok {
		return WorkflowKey{}, domain.Unavailable
	}
	// Keep the digest after acknowledgement to prevent reuse of the attempt.
	if err := b.files.SaveCopy(dir+"/sha256", []byte(digest)); err != nil {
		return WorkflowKey{}, err
	}
	if err := copies.SaveWorkflowCopy(dir+"/completion.json", payload); err != nil {
		return WorkflowKey{}, err
	}
	return key, nil
}

type workflowCopy struct {
	store   workflowCopyStore
	path    string
	payload []byte
	digest  string
}

func (b *Box) loadWorkflow(key WorkflowKey, completion any) (workflowCopy, error) {
	dir, err := key.dir()
	if err != nil {
		return workflowCopy{}, err
	}
	copies, ok := b.files.(workflowCopyStore)
	if !ok {
		return workflowCopy{}, domain.Unavailable
	}
	digest, err := b.files.ReadCopy(dir + "/sha256")
	if err != nil {
		return workflowCopy{}, err
	}
	if !domain.ValidDigest(string(digest)) {
		return workflowCopy{}, domain.BadArtifact
	}
	path := dir + "/completion.json"
	payload, err := copies.ReadWorkflowCopy(path, string(digest))
	if err != nil {
		return workflowCopy{}, err
	}
	if domain.Hash(payload) != string(digest) {
		return workflowCopy{}, domain.Changed
	}
	if json.Unmarshal(payload, completion) != nil {
		return workflowCopy{}, domain.BadArtifact
	}
	return workflowCopy{copies, path, payload, string(digest)}, nil
}

func (c workflowCopy) confirm() error {
	err := c.store.RemoveWorkflowCopy(c.path, c.payload)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// ResendWorkflowCompletion retains pending bytes until DeviceClient verifies
// the exact control receipt. A transport error leaves the request available.
func (b *Box) ResendWorkflowCompletion(ctx context.Context, worker client.DeviceClient, key WorkflowKey) (domain.WorkflowCompletionReceipt, error) {
	var completion domain.WorkflowExecuteCompletion
	saved, err := b.loadWorkflow(key, &completion)
	if err != nil {
		return domain.WorkflowCompletionReceipt{}, err
	}
	if _, _, canonical, err := completion.Digests(); err != nil || canonical != saved.digest ||
		completion.ProjectID != key.ProjectID || completion.RunID != key.RunID || completion.Attempt != key.Attempt {
		return domain.WorkflowCompletionReceipt{}, domain.BadArtifact
	}
	receipt, err := worker.CompleteWorkflowExecute(ctx, completion)
	if err != nil {
		return domain.WorkflowCompletionReceipt{}, err
	}
	return receipt, saved.confirm()
}

// ResendWorkflowReviewCompletion sends only the saved decision. An archived
// receipt records late evidence for the original attempt and is returned as is.
func (b *Box) ResendWorkflowReviewCompletion(ctx context.Context, worker client.DeviceClient, key WorkflowKey) (domain.WorkflowReviewCompletionReceipt, error) {
	var completion domain.WorkflowReviewCompletion
	saved, err := b.loadWorkflow(key, &completion)
	if err != nil {
		return domain.WorkflowReviewCompletionReceipt{}, err
	}
	if canonical, err := completion.Digest(); err != nil || canonical != saved.digest ||
		completion.ProjectID != key.ProjectID || completion.RunID != key.RunID || completion.Attempt != key.Attempt {
		return domain.WorkflowReviewCompletionReceipt{}, domain.BadArtifact
	}
	receipt, err := worker.CompleteWorkflowReview(ctx, completion)
	if err != nil {
		return domain.WorkflowReviewCompletionReceipt{}, err
	}
	return receipt, saved.confirm()
}
