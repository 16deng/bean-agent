package domain

import "time"

const (
	FollowVerifyDeliveredOnce       = "verify_delivered_once_300s"
	FollowObservationMaxAge         = 5 * time.Second
	FollowBlocked             Fault = "follow_blocked"
	FollowObservationBlocked  Fault = "follow_observation_blocked"
)

type FollowSelectionInput struct {
	Digest string `json:"sha256"`
	Run    int    `json:"run_id"`
}

type FollowSelection struct {
	Revision   int    `json:"revision"`
	Digest     string `json:"sha256"`
	Run        int    `json:"run_id"`
	SelectedBy string `json:"selected_by"`
}

type FollowClaimInput struct {
	Revision      int `json:"revision"`
	ExpectedEpoch int `json:"expected_epoch"`
	ExpectedRun   int `json:"expected_run_id,omitempty"`
}

type FollowReceipt struct {
	Revision          int       `json:"revision"`
	PlanDigest        string    `json:"plan_sha256"`
	Run               int       `json:"run_id"`
	Attempt           string    `json:"attempt_id"`
	CandidateDigest   string    `json:"candidate_sha256"`
	MainName          string    `json:"main_name"`
	MainEpoch         int       `json:"main_epoch"`
	ObservationSource string    `json:"observation_source"`
	CheckedAt         time.Time `json:"checked_at"`
	Phase             string    `json:"phase"`
}

type FollowResult struct {
	FollowReceipt
	Replayed bool `json:"replayed"`
}

type MainPresence struct {
	Main       Coordinator `json:"main"`
	Connection string      `json:"connection"`
	Activity   string      `json:"activity"`
	Source     string      `json:"source,omitempty"`
	PID        int         `json:"pid,omitempty"`
	ObservedAt *time.Time  `json:"observed_at,omitempty"`
}

// FollowTruth deliberately makes a zero-value observation incomplete.
type FollowTruth uint8

const (
	FollowUnknown FollowTruth = iota
	FollowFalse
	FollowTrue
)

// FollowObservation is trusted local observer input, never a request DTO.
type FollowObservation struct {
	Main      Coordinator
	Idle      FollowTruth
	Draft     FollowTruth
	Queued    FollowTruth
	HumanHeld FollowTruth
	Paused    FollowTruth
}

func (o FollowObservation) SafeFor(main Coordinator) bool {
	return o.Main.Thread == main.Thread && o.Main.Name == main.Name && o.Main.Epoch == main.Epoch &&
		o.Idle == FollowTrue && o.Draft == FollowFalse && o.Queued == FollowFalse &&
		o.HumanHeld == FollowFalse && o.Paused == FollowFalse
}
