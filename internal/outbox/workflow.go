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
	key := WorkflowKey{ProjectID: completion.ProjectID, RunID: completion.RunID, Attempt: completion.Attempt}
	dir, err := key.dir()
	if err != nil {
		return WorkflowKey{}, err
	}
	_, _, digest, err := completion.Digests()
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

// ResendWorkflowCompletion retains pending bytes until DeviceClient verifies
// the exact control receipt. A transport error leaves the request available.
func (b *Box) ResendWorkflowCompletion(ctx context.Context, worker client.DeviceClient, key WorkflowKey) (domain.WorkflowCompletionReceipt, error) {
	dir, err := key.dir()
	if err != nil {
		return domain.WorkflowCompletionReceipt{}, err
	}
	copies, ok := b.files.(workflowCopyStore)
	if !ok {
		return domain.WorkflowCompletionReceipt{}, domain.Unavailable
	}
	digest, err := b.files.ReadCopy(dir + "/sha256")
	if err != nil {
		return domain.WorkflowCompletionReceipt{}, err
	}
	if !domain.ValidDigest(string(digest)) {
		return domain.WorkflowCompletionReceipt{}, domain.BadArtifact
	}
	path := dir + "/completion.json"
	payload, err := copies.ReadWorkflowCopy(path, string(digest))
	if err != nil {
		return domain.WorkflowCompletionReceipt{}, err
	}
	if domain.Hash(payload) != string(digest) {
		return domain.WorkflowCompletionReceipt{}, domain.Changed
	}
	var completion domain.WorkflowExecuteCompletion
	if json.Unmarshal(payload, &completion) != nil || completion.ProjectID != key.ProjectID ||
		completion.RunID != key.RunID || completion.Attempt != key.Attempt {
		return domain.WorkflowCompletionReceipt{}, domain.BadArtifact
	}
	if _, _, canonical, err := completion.Digests(); err != nil || canonical != string(digest) {
		return domain.WorkflowCompletionReceipt{}, domain.BadArtifact
	}
	receipt, err := worker.CompleteWorkflowExecute(ctx, completion)
	if err != nil {
		return domain.WorkflowCompletionReceipt{}, err
	}
	if err := copies.RemoveWorkflowCopy(path, payload); err != nil && !errors.Is(err, os.ErrNotExist) {
		return receipt, err
	}
	return receipt, nil
}
