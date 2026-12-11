package domain

import (
	"regexp"
	"strings"
	"time"
)

var nativeCLI = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func ValidNativeLaunchID(id string) bool {
	key, ok := strings.CutPrefix(id, "native-")
	return ok && ValidDigest(key)
}

type NativeObservation struct {
	Kind     string `json:"kind"`
	PID      int    `json:"pid"`
	CLI      string `json:"cli"`
	ExitCode *int   `json:"exit_code,omitempty"`
}

func (o NativeObservation) Validate(id string) error {
	if !ValidNativeLaunchID(id) || !nativeCLI.MatchString(o.CLI) || o.PID < 1 || o.PID > 2147483647 {
		return Invalid
	}
	switch o.Kind {
	case "ready":
		if o.ExitCode == nil {
			return nil
		}
	case "exit":
		if o.ExitCode != nil && *o.ExitCode >= 0 && *o.ExitCode <= 255 {
			return nil
		}
	}
	return Invalid
}

type NativeSession struct {
	LaunchID string     `json:"launch_id"`
	CLI      string     `json:"cli"`
	PID      int        `json:"pid"`
	ReadyAt  time.Time  `json:"ready_at"`
	ExitedAt *time.Time `json:"exited_at,omitempty"`
	ExitCode *int       `json:"exit_code,omitempty"`
}

type NativeSessionList struct {
	ThreadID string          `json:"thread_id"`
	Sessions []NativeSession `json:"sessions"`
}
