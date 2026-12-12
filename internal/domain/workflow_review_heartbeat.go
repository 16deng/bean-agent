package domain

import "time"

// WorkflowReviewHeartbeatReceipt returns the running assignment and the
// heartbeat recorded for that exact review attempt.
type WorkflowReviewHeartbeatReceipt struct {
	WorkflowReviewStartReceipt
	LastHeartbeatAt time.Time `json:"last_heartbeat_at"`
}
