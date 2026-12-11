package domain

type Coordinator struct {
	Thread string `json:"thread_id"`
	Name   string `json:"name"`
	Epoch  int    `json:"epoch"`
}

type MainHandoff struct {
	ExpectedEpoch int    `json:"expected_epoch"`
	Name          string `json:"name"`
	Digest        string `json:"sha256"`
}
