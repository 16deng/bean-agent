package domain

import (
	"encoding/json"
	"strconv"
	"unicode/utf8"
)

func (r *WorkflowExecuteRetryRequest) UnmarshalJSON(raw []byte) error {
	var request WorkflowExecuteRetryRequest
	var evidence json.RawMessage
	if err := decodeWorkflowFields(raw, map[string]any{
		"revision": &request.Revision, "digest": &request.Digest, "issue_key": &request.IssueKey,
		"idempotency_key": &request.IdempotencyKey, "base_commit": &request.BaseCommit,
		"worker_stopped": &request.WorkerStopped, "stopped_evidence": &evidence,
	}); err != nil {
		return err
	}
	var err error
	request.StoppedEvidence, err = DecodeWorkflowStoppedEvidence(evidence)
	if err != nil {
		return err
	}
	*r = request
	return nil
}

// DecodeWorkflowStoppedEvidence preserves exact evidence text across HTTP by
// rejecting malformed Unicode escapes that encoding/json would replace.
func DecodeWorkflowStoppedEvidence(raw []byte) (string, error) {
	var text string
	if len(raw) == 0 || raw[0] != '"' || !ValidWorkflowJSONText(raw) || json.Unmarshal(raw, &text) != nil {
		return "", Invalid
	}
	return text, nil
}

// ValidWorkflowJSONText rejects malformed text before encoding/json can
// silently replace it in approved paths, check arguments or evidence.
func ValidWorkflowJSONText(raw []byte) bool {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	// Given a valid JSON document, backslashes occur only in strings and
	// each Unicode escape has exactly four hex digits.
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		code, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		switch {
		case code >= 0xdc00 && code <= 0xdfff:
			return false
		case code >= 0xd800 && code <= 0xdbff:
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return false
			}
			trailing, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if trailing < 0xdc00 || trailing > 0xdfff {
				return false
			}
			i += 6
		}
	}
	return true
}
