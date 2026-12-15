package mux

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

var taskIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// DispatchStatus tracks the lifecycle of a proposed task plan.
type DispatchStatus string

const (
	PlanPendingConfirm DispatchStatus = "pending_confirm"
	PlanApproved       DispatchStatus = "approved"
	PlanRejected       DispatchStatus = "rejected"
)

// DispatchTask describes one worker task proposed by the main conversation.
type DispatchTask struct {
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	Brief         string   `json:"brief"`
	Worker        string   `json:"worker"`
	DependsOn     []string `json:"depends_on,omitempty"`
	RequireReview bool     `json:"require_review,omitempty"`
}

// DispatchPlan is a multi-task dispatch proposal requiring human confirmation (#1).
type DispatchPlan struct {
	ID        string         `json:"id,omitempty"`
	Goal      string         `json:"goal"`
	Tasks     []DispatchTask `json:"tasks"`
	Status    DispatchStatus `json:"status,omitempty"`
	CreatedAt time.Time      `json:"created_at,omitempty"`
}

// Validate checks task structure, field bounds, dependency existence, and acyclicity.
func (p DispatchPlan) Validate() error {
	if !validShortText(p.Goal, 512) {
		return errors.New("plan goal must be non-empty UTF-8 within 512 bytes")
	}
	if len(p.Tasks) == 0 || len(p.Tasks) > 16 {
		return errors.New("plan must contain between 1 and 16 tasks")
	}
	byID := make(map[string]DispatchTask, len(p.Tasks))
	for _, t := range p.Tasks {
		if !taskIDPattern.MatchString(t.ID) {
			return fmt.Errorf("invalid task id %q", t.ID)
		}
		if _, dup := byID[t.ID]; dup {
			return fmt.Errorf("duplicate task id %q", t.ID)
		}
		if !validShortText(t.Title, 160) {
			return fmt.Errorf("task %q: title is required", t.ID)
		}
		if strings.TrimSpace(t.Brief) == "" || !utf8.ValidString(t.Brief) || len(t.Brief) > 16384 || strings.ContainsRune(t.Brief, 0) {
			return fmt.Errorf("task %q: brief must be non-empty UTF-8 within 16 KiB without NUL bytes", t.ID)
		}
		if !validShortText(t.Worker, 256) {
			return fmt.Errorf("task %q: worker CLI command is required", t.ID)
		}
		byID[t.ID] = t
	}
	for _, t := range p.Tasks {
		seenDep := make(map[string]struct{}, len(t.DependsOn))
		for _, dep := range t.DependsOn {
			if dep == t.ID {
				return fmt.Errorf("task %q cannot depend on itself", t.ID)
			}
			if _, ok := byID[dep]; !ok {
				return fmt.Errorf("task %q depends on unknown task %q", t.ID, dep)
			}
			if _, dup := seenDep[dep]; dup {
				return fmt.Errorf("task %q has duplicate dependency %q", t.ID, dep)
			}
			seenDep[dep] = struct{}{}
		}
	}
	// Detect dependency cycles via 3-color DFS.
	color := make(map[string]uint8, len(p.Tasks))
	var visit func(id string) error
	visit = func(id string) error {
		color[id] = 1
		for _, dep := range byID[id].DependsOn {
			switch color[dep] {
			case 1:
				return fmt.Errorf("dependency cycle involving task %q", dep)
			case 0:
				if err := visit(dep); err != nil {
					return err
				}
			}
		}
		color[id] = 2
		return nil
	}
	for _, t := range p.Tasks {
		if color[t.ID] == 0 {
			if err := visit(t.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReadyTasks returns tasks that are not yet completed and whose dependencies
// are all present in completed.
func (p DispatchPlan) ReadyTasks(completed map[string]bool) []DispatchTask {
	var ready []DispatchTask
	for _, t := range p.Tasks {
		if completed[t.ID] {
			continue
		}
		ok := true
		for _, dep := range t.DependsOn {
			if !completed[dep] {
				ok = false
				break
			}
		}
		if ok {
			ready = append(ready, t)
		}
	}
	return ready
}

func validShortText(s string, maxBytes int) bool {
	return len(s) > 0 && len(s) <= maxBytes && utf8.ValidString(s) &&
		strings.TrimSpace(s) != "" && !strings.ContainsFunc(s, unicode.IsControl)
}

// DispatchBackend is the unified orchestration interface used by bean mux.
// Both the local in-memory/file backend and the RD-02 PostgreSQL/HTTP control
// server can implement this interface without changing the TUI or CLI bridge.
type DispatchBackend interface {
	SubmitPlan(plan DispatchPlan) (DispatchPlan, error)
	PendingPlan() (DispatchPlan, bool)
	ApprovePlan(id string) (DispatchPlan, error)
	RejectPlan(id string) (DispatchPlan, error)
	ToggleTaskReview(planID, taskID string) (DispatchPlan, error)
}

// MemoryDispatchBackend is the lightweight local implementation of CollabBackend.
type MemoryDispatchBackend struct {
	mu         sync.Mutex
	seq        int
	commentSeq int
	pending    *DispatchPlan
	active     *DispatchPlan
	tasks      map[string]*TaskRuntime
	taskOrder  []string
	history    []DispatchPlan
	deliveries []DeliveryReceipt
}

func NewMemoryDispatchBackend() *MemoryDispatchBackend {
	return &MemoryDispatchBackend{}
}

func (m *MemoryDispatchBackend) SubmitPlan(plan DispatchPlan) (DispatchPlan, error) {
	if err := plan.Validate(); err != nil {
		return DispatchPlan{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending != nil {
		return DispatchPlan{}, fmt.Errorf("plan %s is already awaiting confirmation", m.pending.ID)
	}
	m.seq++
	plan.ID = fmt.Sprintf("plan-%d", m.seq)
	plan.Status = PlanPendingConfirm
	plan.CreatedAt = time.Now().UTC()
	copied := clonePlan(plan)
	m.pending = &copied
	return clonePlan(plan), nil
}

func (m *MemoryDispatchBackend) PendingPlan() (DispatchPlan, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil {
		return DispatchPlan{}, false
	}
	return clonePlan(*m.pending), true
}

func (m *MemoryDispatchBackend) ApprovePlan(id string) (DispatchPlan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil || m.pending.ID != id {
		return DispatchPlan{}, fmt.Errorf("no pending plan matching %q", id)
	}
	m.pending.Status = PlanApproved
	approved := clonePlan(*m.pending)
	m.history = append(m.history, approved)
	m.pending = nil
	m.initActiveTasksLocked(approved)
	return approved, nil
}

func (m *MemoryDispatchBackend) RejectPlan(id string) (DispatchPlan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil || m.pending.ID != id {
		return DispatchPlan{}, fmt.Errorf("no pending plan matching %q", id)
	}
	m.pending.Status = PlanRejected
	rejected := clonePlan(*m.pending)
	m.history = append(m.history, rejected)
	m.pending = nil
	return rejected, nil
}

func (m *MemoryDispatchBackend) ToggleTaskReview(planID, taskID string) (DispatchPlan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil || m.pending.ID != planID {
		return DispatchPlan{}, fmt.Errorf("no pending plan matching %q", planID)
	}
	for i := range m.pending.Tasks {
		if m.pending.Tasks[i].ID == taskID {
			m.pending.Tasks[i].RequireReview = !m.pending.Tasks[i].RequireReview
			return clonePlan(*m.pending), nil
		}
	}
	return DispatchPlan{}, fmt.Errorf("unknown task %q in plan %q", taskID, planID)
}

func clonePlan(p DispatchPlan) DispatchPlan {
	out := p
	out.Tasks = make([]DispatchTask, len(p.Tasks))
	for i, t := range p.Tasks {
		out.Tasks[i] = t
		if len(t.DependsOn) > 0 {
			out.Tasks[i].DependsOn = append([]string(nil), t.DependsOn...)
		}
	}
	return out
}

// SkillPrompt returns the concise agent-facing instructions for any main CLI
// running inside bean mux so it can propose multi-task dispatches through the
// unified bridge.
func SkillPrompt() string {
	return strings.TrimSpace(`
# BeanAgent Main-Agent Dispatch Bridge

When running inside BeanAgent (BEAN_MUX=1 and BEAN_MUX_SOCKET is set), you can
propose multi-task work to the human operator for confirmation via stdin JSON:

    bean mux dispatch <<'EOF'
    {
      "goal": "Short summary of the goal",
      "tasks": [
        {
          "id": "api",
          "title": "Implement API change",
          "brief": "Detailed instructions for this worker",
          "worker": "codex",
          "depends_on": [],
          "require_review": false
        }
      ]
    }
    EOF

Rules:
- Submitting a plan ONLY queues it for human confirmation; workers will not
  start until the operator confirms in the BeanAgent TUI.
- Use "depends_on" to chain tasks that must be refined and accepted in order.
- "require_review" defaults to false (review-free) unless strict review is needed.
`) + "\n"
}
