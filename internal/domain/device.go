package domain

const (
	AlreadyPaired       Fault = "already_paired"
	InvalidPairing      Fault = "invalid_pairing"
	InvalidDeviceTicket Fault = "invalid_device_ticket"
)

// PairCode and DeviceSession are one-time delivery envelopes, not log values.
type PairCode struct {
	Code   string `json:"code"`
	Device string `json:"device"`
}

type DeviceSession struct {
	Ticket string `json:"ticket"`
	Thread string `json:"thread_id"`
	Device string `json:"device"`
}

// DeviceIdentity is the worker identity established by a successful ticket lookup.
type DeviceIdentity struct {
	Thread string
	Device string
	Role   string
}
