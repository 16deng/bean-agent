package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
)

type lineChange struct {
	Line int    `json:"line"`
	Text string `json:"text"`
}

type deliveryDiff struct {
	Run        int          `json:"run_id"`
	Path       string       `json:"actual_path"`
	InputHash  string       `json:"input_sha256"`
	OutputHash string       `json:"output_sha256"`
	Changed    bool         `json:"changed"`
	Removed    []lineChange `json:"removed"`
	Added      []lineChange `json:"added"`
}

func showDiff(ctx context.Context, c client.Client, run int, out io.Writer) error {
	raw, err := c.ReadDelivery(ctx, run)
	switch err {
	case domain.Denied, domain.Missing, domain.Invalid, domain.Unavailable, domain.Pending,
		domain.Fault("unauthenticated"), domain.Fault("internal_error"), client.ErrNoReply:
		return err
	case nil:
	default:
		return domain.BadArtifact
	}
	var v domain.Inspection
	if !utf8.Valid(raw) || json.Unmarshal(raw, &v) != nil || !uniqueInspectionFields(raw, true) ||
		v.Thread != domain.Thread || v.Run != run {
		return domain.BadArtifact
	}
	switch v.WriteState {
	case "pending", string(domain.Pending), string(domain.Changed):
		return domain.Pending
	case "written":
	default:
		return domain.BadArtifact
	}
	if v.RunState != "succeeded" || v.ActualPath == "" || v.ActualPath != approvedDeliveryPath(run, v.Spec) ||
		!validDiffText(v.Input, v.InputHash) || !domain.ValidDigest(v.OutputHash) {
		return domain.BadArtifact
	}
	if len(v.File) == 0 {
		return domain.Pending // Inspect omitted a missing, unreadable or changed file.
	}
	if !validDiffText(v.File, v.OutputHash) {
		return domain.BadArtifact
	}
	removed, added := lineChanges(string(v.Input), string(v.File))
	return json.NewEncoder(out).Encode(deliveryDiff{
		Run: run, Path: v.ActualPath, InputHash: v.InputHash, OutputHash: v.OutputHash,
		Changed: len(removed)+len(added) > 0, Removed: removed, Added: added,
	})
}

// The decoded JSON has valid syntax. Reject ambiguous field names in the
// inspection and spec, and require the service's base64 string representation.
func uniqueInspectionFields(raw []byte, inspection bool) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || key == "" || seen[key] || strings.ContainsFunc(key, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_'
		}) {
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return false
		}
		if inspection {
			switch key {
			case "spec":
				if !uniqueInspectionFields(value, false) {
					return false
				}
			case "input", "actual_file":
				if value[0] != '"' {
					return false
				}
			}
		}
	}
	return true
}

func approvedDeliveryPath(run int, spec domain.Spec) string {
	switch {
	case spec.Operation == domain.FirstLine && spec.Path == domain.Report && spec.Output == "":
		return domain.Report
	case spec.Operation == domain.FirstLine && spec.Path == domain.Report && spec.Output == domain.VersionPath:
		return domain.VersionFile(run)
	case spec.Operation == coding.Operation && spec.Path == coding.Path && spec.Output == coding.OutputPath:
		return domain.CodingFile(run)
	default:
		return ""
	}
}

func validDiffText(body []byte, hash string) bool {
	return len(body) > 0 && len(body) <= domain.MaxReport && utf8.Valid(body) &&
		bytes.IndexByte(body, 0) < 0 && domain.Hash(body) == hash
}

func textLines(s string) []string {
	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func lineChanges(input, output string) (removed, added []lineChange) {
	before, after := textLines(input), textLines(output)
	prefix := 0
	for len(before) > 0 && len(after) > 0 && before[0] == after[0] {
		before, after = before[1:], after[1:]
		prefix++
	}
	for len(before) > 0 && len(after) > 0 && before[len(before)-1] == after[len(after)-1] {
		before, after = before[:len(before)-1], after[:len(after)-1]
	}
	// Keep one row of longest-common-subsequence lengths and one decision bit
	// per cell. The receipt's size limit caps this table at 8 MiB. Ties remove
	// the old line first so repeated lines have deterministic positions.
	width := len(after)
	scores := make([]int, width+1)
	insert := make([]byte, (len(before)*width+7)/8)
	for i := len(before) - 1; i >= 0; i-- {
		diagonal := 0
		for j := width - 1; j >= 0; j-- {
			down := scores[j]
			switch {
			case before[i] == after[j]:
				scores[j] = diagonal + 1
			case scores[j+1] > down:
				scores[j] = scores[j+1]
				cell := i*width + j
				insert[cell/8] |= 1 << (cell % 8)
			}
			diagonal = down
		}
	}
	removed, added = []lineChange{}, []lineChange{}
	for i, j := 0, 0; i < len(before) || j < width; {
		cell := i*width + j
		switch {
		case i < len(before) && j < width && before[i] == after[j]:
			i++
			j++
		case i == len(before) || (j < width && insert[cell/8]&(1<<(cell%8)) != 0):
			added = append(added, lineChange{prefix + j + 1, after[j]})
			j++
		default:
			removed = append(removed, lineChange{prefix + i + 1, before[i]})
			i++
		}
	}
	return removed, added
}
