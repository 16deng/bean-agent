package domain

const ArchivePageSize = 32

type ArchivePage struct {
	Run     int      `json:"run_id"`
	Attempt string   `json:"attempt_id"`
	Hashes  []string `json:"sha256s"`
	Next    string   `json:"next_after"`
}
