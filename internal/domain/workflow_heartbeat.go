package domain

import "time"

type WorkflowHeartbeatReceipt struct {
	WorkflowStartReceipt
	LastHeartbeatAt time.Time `json:"last_heartbeat_at"`
}
