package mux

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

// TaskPhase tracks a single task's progress after plan approval.
type TaskPhase string

const (
	TaskWaitingDeps     TaskPhase = "waiting_deps"
	TaskWaitingLocalDir TaskPhase = "waiting_local_directory"
	TaskRunning         TaskPhase = "running"
	TaskAccepted        TaskPhase = "accepted"
)

// TaskComment records a Multica-style steering comment left on a task.
type TaskComment struct {
	ID        string    `json:"id"`
	TaskID    string    `json:"task_id"`
	Author    string    `json:"author"`
	Text      string    `json:"text"`
	At        time.Time `json:"at"`
	Delivered bool      `json:"delivered"`
}

// TaskRuntime holds the live orchestration state for one approved task.
type TaskRuntime struct {
	PlanID     string        `json:"plan_id"`
	Task       DispatchTask  `json:"task"`
	Phase      TaskPhase     `json:"phase"`
	Reviewed   bool          `json:"reviewed"`
	ReviewNote string        `json:"review_note,omitempty"`
	Comments   []TaskComment `json:"comments,omitempty"`
	DiffStat   string        `json:"diff_stat,omitempty"`
	Patch      string        `json:"patch,omitempty"`

	reviewedPatchDigest string
}

// CollabBackend extends DispatchBackend with per-task comments, optional review,
// and sequential dependency acceptance gating (Human Confirmation #2).
type CollabBackend interface {
	DispatchBackend
	ActivePlan() (DispatchPlan, bool)
	ListTasks() []TaskRuntime
	TaskRecord(taskID string) (TaskRuntime, bool)
	MarkTaskRunning(taskID string) error
	AddComment(taskID, author, text string, delivered bool) (TaskComment, error)
	MarkReviewed(planID, taskID, patch, note string) error
	ToggleActiveTaskReview(taskID string) (bool, error)
	AcceptTask(planID, taskID, diffStat, patch string, land func([]string) error) (readyDownstream []DispatchTask, err error)
	UpstreamPatchesFor(taskID string) []string
	RecordDelivery(receipt DeliveryReceipt) error
	Deliveries() []DeliveryReceipt
}

// ValidateCommentText checks that a steering comment is valid UTF-8 within limits.
func ValidateCommentText(text string) error {
	if strings.TrimSpace(text) == "" || !utf8.ValidString(text) || len(text) > 8192 || strings.ContainsRune(text, 0) {
		return errors.New("comment text must be non-empty UTF-8 within 8192 bytes")
	}
	return nil
}

func (m *MemoryDispatchBackend) initActiveTasksLocked(plan DispatchPlan) {
	cp := clonePlan(plan)
	m.active = &cp
	m.tasks = make(map[string]*TaskRuntime, len(plan.Tasks))
	m.taskOrder = make([]string, 0, len(plan.Tasks))
	for _, t := range plan.Tasks {
		m.taskOrder = append(m.taskOrder, t.ID)
		m.tasks[t.ID] = &TaskRuntime{
			PlanID: plan.ID,
			Task:   t,
			Phase:  TaskWaitingDeps,
		}
	}
}

func (m *MemoryDispatchBackend) ActivePlan() (DispatchPlan, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active == nil {
		return DispatchPlan{}, false
	}
	return clonePlan(*m.active), true
}

func (m *MemoryDispatchBackend) ListTasks() []TaskRuntime {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]TaskRuntime, 0, len(m.taskOrder))
	for _, id := range m.taskOrder {
		if tr, ok := m.tasks[id]; ok {
			out = append(out, cloneTaskRuntime(*tr))
		}
	}
	return out
}

func (m *MemoryDispatchBackend) TaskRecord(taskID string) (TaskRuntime, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tr, ok := m.tasks[taskID]
	if !ok {
		return TaskRuntime{}, false
	}
	return cloneTaskRuntime(*tr), true
}

func (m *MemoryDispatchBackend) MarkTaskRunning(taskID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tr, ok := m.tasks[taskID]
	if !ok {
		return fmt.Errorf("unknown active task %q", taskID)
	}
	if tr.Phase == TaskAccepted {
		return fmt.Errorf("task %q is already accepted", taskID)
	}
	tr.Phase = TaskRunning
	return nil
}

func (m *MemoryDispatchBackend) AddComment(taskID, author, text string, delivered bool) (TaskComment, error) {
	if err := ValidateCommentText(text); err != nil {
		return TaskComment{}, err
	}
	if strings.TrimSpace(author) == "" {
		author = "user"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tr, ok := m.tasks[taskID]
	if !ok {
		return TaskComment{}, fmt.Errorf("unknown active task %q", taskID)
	}
	m.commentSeq++
	c := TaskComment{
		ID:        fmt.Sprintf("c-%d", m.commentSeq),
		TaskID:    taskID,
		Author:    author,
		Text:      text,
		At:        time.Now().UTC(),
		Delivered: delivered,
	}
	tr.Comments = append(tr.Comments, c)
	return c, nil
}

func (m *MemoryDispatchBackend) MarkReviewed(planID, taskID, patch, note string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tr, ok := m.tasks[taskID]
	if !ok || tr.PlanID != planID {
		return fmt.Errorf("unknown active task %q", taskID)
	}
	if tr.Phase != TaskRunning {
		return fmt.Errorf("task %q is not running (phase: %s)", taskID, tr.Phase)
	}
	tr.Reviewed = true
	tr.reviewedPatchDigest = domain.Hash([]byte(patch))
	tr.ReviewNote = sanitizeOneLine(note)
	return nil
}

// UpstreamPatchesFor returns accepted patches from taskID's transitive DependsOn
// ancestors in topological order (excluding unrelated parallel tasks).
func (m *MemoryDispatchBackend) UpstreamPatchesFor(taskID string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.upstreamPatchesLocked(taskID)
}

func (m *MemoryDispatchBackend) upstreamPatchesLocked(taskID string) []string {
	visited := make(map[string]bool)
	var patches []string
	var walk func(id string)
	walk = func(id string) {
		tr, ok := m.tasks[id]
		if !ok {
			return
		}
		for _, dep := range tr.Task.DependsOn {
			if visited[dep] {
				continue
			}
			visited[dep] = true
			walk(dep)
			if depRec, ok := m.tasks[dep]; ok && depRec.Phase == TaskAccepted && strings.TrimSpace(depRec.Patch) != "" {
				patches = append(patches, depRec.Patch)
			}
		}
	}
	walk(taskID)
	return patches
}

func (m *MemoryDispatchBackend) ToggleActiveTaskReview(taskID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tr, ok := m.tasks[taskID]
	if !ok {
		return false, fmt.Errorf("unknown active task %q", taskID)
	}
	if tr.Phase == TaskAccepted {
		return tr.Task.RequireReview, fmt.Errorf("task %q is already accepted", taskID)
	}
	tr.Task.RequireReview = !tr.Task.RequireReview
	return tr.Task.RequireReview, nil
}

// AcceptTask validates the inspected version, lands it in local prototype mode,
// then marks the task accepted and returns newly ready dependencies.
func (m *MemoryDispatchBackend) AcceptTask(planID, taskID, diffStat, patch string, land func([]string) error) ([]DispatchTask, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active == nil || m.active.ID != planID {
		return nil, errors.New("the inspected plan is no longer active")
	}
	tr, ok := m.tasks[taskID]
	if !ok {
		return nil, fmt.Errorf("unknown active task %q", taskID)
	}
	if tr.Phase == TaskWaitingDeps {
		return nil, fmt.Errorf("task %q is still waiting on upstream dependencies", taskID)
	}
	if tr.Phase == TaskAccepted {
		return nil, fmt.Errorf("task %q is already accepted", taskID)
	}
	if tr.Task.RequireReview && (!tr.Reviewed || tr.reviewedPatchDigest != domain.Hash([]byte(patch))) {
		return nil, fmt.Errorf("task %q requires review for the inspected patch", taskID)
	}
	if land == nil {
		return nil, errors.New("a local delivery operation is required")
	}
	if err := land(m.upstreamPatchesLocked(taskID)); err != nil {
		return nil, err
	}
	tr.Phase = TaskAccepted
	tr.DiffStat = diffStat
	tr.Patch = patch

	accepted := make(map[string]bool, len(m.tasks))
	for id, rec := range m.tasks {
		if rec.Phase == TaskAccepted {
			accepted[id] = true
		}
	}
	candidates := m.active.ReadyTasks(accepted)
	var newlyReady []DispatchTask
	for _, cand := range candidates {
		if rec, exists := m.tasks[cand.ID]; exists && rec.Phase == TaskWaitingDeps {
			newlyReady = append(newlyReady, cand)
		}
	}
	return newlyReady, nil
}

func (m *MemoryDispatchBackend) RecordDelivery(receipt DeliveryReceipt) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deliveries = append(m.deliveries, receipt)
	return nil
}

func (m *MemoryDispatchBackend) Deliveries() []DeliveryReceipt {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]DeliveryReceipt(nil), m.deliveries...)
}

func cloneTaskRuntime(tr TaskRuntime) TaskRuntime {
	out := tr
	if len(tr.Task.DependsOn) > 0 {
		out.Task.DependsOn = append([]string(nil), tr.Task.DependsOn...)
	}
	if len(tr.Comments) > 0 {
		out.Comments = append([]TaskComment(nil), tr.Comments...)
	}
	return out
}
