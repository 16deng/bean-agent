package mux

import (
	"fmt"
	"strings"
	"time"
)

// DeliveryMode describes how an accepted task's patch was safely landed.
type DeliveryMode string

const (
	DeliveryWorkingTree DeliveryMode = "working_tree"
	DeliveryBranch      DeliveryMode = "branch"
	DeliveryNoChanges   DeliveryMode = "no_changes"
)

// DeliveryReceipt records the safe delivery outcome for an accepted task.
type DeliveryReceipt struct {
	PlanID      string       `json:"plan_id"`
	TaskID      string       `json:"task_id"`
	Mode        DeliveryMode `json:"mode"`
	Branch      string       `json:"branch,omitempty"`
	DiffStat    string       `json:"diff_stat,omitempty"`
	SummarySent bool         `json:"summary_sent"`
	At          time.Time    `json:"at"`
}

// FormatMainDeliverySummary formats a concise single-line delivery notice
// injected back into the main conversation session.
func FormatMainDeliverySummary(rec DeliveryReceipt) string {
	target := string(rec.Mode)
	if rec.Mode == DeliveryBranch && rec.Branch != "" {
		target = "branch:" + sanitizeOneLine(rec.Branch)
	}
	stat := firstStatSummary(rec.DiffStat)
	if stat != "" {
		return fmt.Sprintf("# [BeanAgent Delivery] task=%s landed=%s | %s\n", sanitizeOneLine(rec.TaskID), target, stat)
	}
	return fmt.Sprintf("# [BeanAgent Delivery] task=%s landed=%s\n", sanitizeOneLine(rec.TaskID), target)
}

func firstStatSummary(diffStat string) string {
	lines := strings.Split(strings.TrimSpace(diffStat), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := sanitizeOneLine(lines[i])
		if line != "" {
			return line
		}
	}
	return ""
}
