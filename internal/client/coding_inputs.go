package client

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/inputbundle"
)

func (c Client) CodingInputs(ctx context.Context, run int, attempt string) (inputbundle.CodingPayload, error) {
	raw, err := c.readInputs(ctx, run, attempt, "")
	if err != nil {
		return inputbundle.CodingPayload{}, err
	}
	return decodeCodingInputs(raw, run, attempt)
}

func (c Client) CodingInputManifest(ctx context.Context, run int, attempt string) (inputbundle.CodingManifest, error) {
	raw, err := c.readInputs(ctx, run, attempt, "/manifest")
	if err != nil {
		return inputbundle.CodingManifest{}, err
	}
	files, err := codingInputFiles(raw, run, attempt)
	m := inputbundle.CodingManifest{Run: run, Attempt: attempt}
	if err != nil || len(files) != len(m.Files) {
		return inputbundle.CodingManifest{}, domain.BadArtifact
	}
	for i, rawFile := range files {
		f := &m.Files[i]
		if !exactFields(rawFile, map[string]any{"path": &f.Path, "sha256": &f.SHA256}) || !domain.ValidDigest(f.SHA256) {
			return inputbundle.CodingManifest{}, domain.BadArtifact
		}
	}
	return m, nil
}

func (c Client) readInputs(ctx context.Context, run int, attempt, suffix string) (json.RawMessage, error) {
	if run < 1 || run > 2147483647 || !domain.ValidRequestKey(attempt) {
		return nil, domain.Invalid
	}
	url := fmt.Sprintf("/v1/runs/%d/attempts/%s/inputs%s", run, attempt, suffix)
	return c.call(ctx, http.MethodGet, url, nil, http.StatusOK)
}

// ReadCodingInputs treats stdin as untrusted data. Only separately supplied
// command arguments identify the Run and attempt.
func ReadCodingInputs(r io.Reader, run int, attempt string) (inputbundle.CodingPayload, error) {
	raw, err := io.ReadAll(io.LimitReader(r, inputbundle.MaxCodingInputJSON+1))
	if err != nil {
		return inputbundle.CodingPayload{}, domain.Invalid
	}
	return decodeCodingInputs(raw, run, attempt)
}

func decodeCodingInputs(raw []byte, run int, attempt string) (inputbundle.CodingPayload, error) {
	files, err := codingInputFiles(raw, run, attempt)
	if err != nil {
		return inputbundle.CodingPayload{}, err
	}
	payload := inputbundle.CodingPayload{
		Run: run, Attempt: attempt, Files: make([]inputbundle.CodingFile, len(files)),
	}
	for i, rawFile := range files {
		f := &payload.Files[i]
		var data *string
		if !exactFields(rawFile, map[string]any{"path": &f.Path, "data": &data}) || f.Path == "" {
			return inputbundle.CodingPayload{}, domain.Invalid
		}
		if data == nil {
			return inputbundle.CodingPayload{}, domain.Missing
		}
		b, err := base64.StdEncoding.Strict().DecodeString(*data)
		if err != nil || base64.StdEncoding.EncodeToString(b) != *data {
			return inputbundle.CodingPayload{}, domain.Invalid
		}
		f.Data = b
	}
	return payload, nil
}

func codingInputFiles(raw []byte, run int, attempt string) ([]json.RawMessage, error) {
	if len(raw) > inputbundle.MaxCodingInputJSON || !utf8.Valid(raw) {
		return nil, domain.Invalid
	}
	var receivedRun int
	var receivedAttempt string
	var files []json.RawMessage
	if !exactFields(raw, map[string]any{"run_id": &receivedRun, "attempt_id": &receivedAttempt, "files": &files}) || files == nil {
		return nil, domain.Invalid
	}
	if receivedRun != run || receivedAttempt != attempt {
		return nil, domain.BadArtifact
	}
	return files, nil
}
