// Package client connects a single authenticated local client to the control service.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

type Client struct{ Addr, Token string }

var httpClient = &http.Client{Timeout: 160 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
var ErrNoReply = errors.New("did not receive a complete reply from local BeanAgent control")
var invalidReply = errors.New("invalid BeanAgent success response")

const maxReply = 1 << 20

func (c Client) Call(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	return c.call(ctx, method, path, body, 0)
}

func (c Client) call(ctx context.Context, method, path string, body any, wantStatus int) (json.RawMessage, error) {
	return c.response(ctx, method, path, body, wantStatus, nil)
}

func (c Client) response(ctx context.Context, method, path string, body any, wantStatus int, status *int) (json.RawMessage, error) {
	return c.request(ctx, method, path, body, wantStatus, "Bearer "+c.Token, true, status)
}

type replyStatus int

func (s replyStatus) Error() string { return fmt.Sprintf("BeanAgent returned HTTP %d", int(s)) }

func (c Client) request(ctx context.Context, method, path string, body any, wantStatus int, authorization string, exposeFault bool, status *int) (json.RawMessage, error) {
	return c.requestWithReplyLimit(ctx, method, path, body, wantStatus, authorization, exposeFault, status, maxReply)
}

func (c Client) requestWithReplyLimit(ctx context.Context, method, path string, body any, wantStatus int, authorization string, exposeFault bool, status *int, replyLimit int) (json.RawMessage, error) {
	return c.sendRequest(ctx, method, path, body, wantStatus, authorization, exposeFault, status, replyLimit, true)
}

func (c Client) sendRequest(ctx context.Context, method, path string, body any, wantStatus int, authorization string, exposeFault bool, status *int, replyLimit int, rewindBody bool) (json.RawMessage, error) {
	return withResponse(ctx, c.Addr, method, path, body, authorization, rewindBody, func(res *http.Response) (json.RawMessage, error) {
		return readReply(res, wantStatus, exposeFault, status, replyLimit)
	})
}

// Keep the request deadline and body alive until the reader finishes.
func withResponse[T any](ctx context.Context, addr, method, path string, body any, authorization string, rewindBody bool, read func(*http.Response) (T, error)) (T, error) {
	var zero T
	timeout := 10 * time.Second
	if (method == "POST" || method == "PUT") && strings.HasPrefix(path, "/v1/runs/") && strings.HasSuffix(path, "/complete") {
		timeout = 160 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var b bytes.Buffer
	if body != nil {
		if e := json.NewEncoder(&b).Encode(body); e != nil {
			return zero, e
		}
	}
	req, e := http.NewRequestWithContext(ctx, method, "http://"+addr+path, &b)
	if e != nil {
		return zero, e
	}
	if !rewindBody {
		req.GetBody = nil
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	req.Header.Set("Content-Type", "application/json")
	res, e := httpClient.Do(req)
	if e != nil {
		return zero, ErrNoReply
	}
	defer res.Body.Close()
	return read(res)
}

func readReply(res *http.Response, wantStatus int, exposeFault bool, status *int, replyLimit int) (json.RawMessage, error) {
	if status != nil {
		*status = res.StatusCode
	}
	if !exposeFault && res.StatusCode/100 != 2 {
		return nil, replyStatus(res.StatusCode)
	}
	raw, e := io.ReadAll(io.LimitReader(res.Body, int64(replyLimit)+1))
	if res.StatusCode/100 != 2 {
		if e != nil || len(raw) > replyLimit {
			return nil, fmt.Errorf("BeanAgent returned HTTP %d with an incomplete error response", res.StatusCode)
		}
		var f struct {
			Error domain.Fault `json:"error"`
		}
		if json.Unmarshal(raw, &f) == nil && f.Error != "" {
			return raw, f.Error
		}
		return nil, errors.New("invalid BeanAgent error response")
	}
	if len(raw) > replyLimit || (wantStatus != 0 && res.StatusCode != wantStatus) {
		return nil, invalidReply
	}
	if e != nil {
		return nil, ErrNoReply
	}
	return raw, nil
}

// A receipt must carry each specified field exactly once and nothing else.
func exactFields(raw []byte, fields map[string]any) bool {
	return receiptFields(raw, fields, nil)
}

func receiptFields(raw []byte, required, optional map[string]any) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return false
	}
	for dec.More() {
		k, err := dec.Token()
		name, isString := k.(string)
		v, exists := required[name]
		if !exists {
			v, exists = optional[name]
		}
		if err != nil || !isString || !exists || dec.Decode(v) != nil {
			return false
		}
		delete(required, name)
		delete(optional, name)
	}
	tok, err = dec.Token()
	if len(required) != 0 || err != nil || tok != json.Delim('}') {
		return false
	}
	_, err = dec.Token()
	return err == io.EOF
}
func queued(raw []byte, sel domain.Selection) (d domain.Delivery, ok bool) {
	ok = exactFields(raw, map[string]any{"thread_id": &d.Thread, "run_id": &d.Run, "issue_id": &d.Issue, "revision": &d.Revision,
		"run_state": &d.RunState, "issue_state": &d.IssueState, "write_state": &d.WriteState, "input_sha256": &d.InputHash})
	return d, ok && d.Thread == domain.Thread && d.Run > 0 && d.Issue > 0 &&
		d.Revision == sel.Revision && d.RunState == "queued" && d.IssueState == "open" &&
		d.WriteState == "pending" && domain.ValidDigest(d.InputHash)
}

// Report submits existing bytes once. On error the caller keeps its local copy.
func (c Client) Report(ctx context.Context, run int, attempt, hash string, code []byte) (domain.ResultReceipt, error) {
	return report(ctx, c.call, run, attempt, hash, code)
}

func report(ctx context.Context, call func(context.Context, string, string, any, int) (json.RawMessage, error), run int, attempt, hash string, code []byte) (r domain.ResultReceipt, err error) {
	if run < 1 || !domain.ValidRequestKey(attempt) || len(code) == 0 || len(code) > domain.MaxReport || domain.Hash(code) != hash {
		return r, domain.Invalid
	}
	path := fmt.Sprintf("/v1/runs/%d/attempts/%s/complete", run, attempt)
	raw, err := call(ctx, "PUT", path, map[string]any{"candidate": code, "sha256": hash}, http.StatusOK)
	if err != nil {
		return r, err
	}
	if !exactFields(raw, map[string]any{"run_id": &r.Run, "attempt_id": &r.Attempt, "sha256": &r.Hash, "status": &r.State}) ||
		r.Run != run || r.Attempt != attempt || r.Hash != hash || (r.State != "applied" && r.State != "already_applied") {
		return domain.ResultReceipt{}, domain.BadArtifact
	}
	return r, nil
}

// PublishCode asks for a current file receipt; a historical delivery cannot
// substitute for the control service reopening the authorized version.
func (c Client) PublishCode(ctx context.Context, run int, attempt, hash string) (r domain.WriteReceipt, err error) {
	if run < 1 || !domain.ValidRequestKey(attempt) || !domain.ValidDigest(hash) {
		return r, domain.Invalid
	}
	path := fmt.Sprintf("/v1/runs/%d/attempts/%s/publish", run, attempt)
	raw, err := c.call(ctx, "PUT", path, map[string]string{"sha256": hash}, http.StatusOK)
	if err != nil {
		return r, err
	}
	if !exactFields(raw, map[string]any{"run_id": &r.Run, "attempt_id": &r.Attempt, "sha256": &r.Hash, "actual_path": &r.Path}) ||
		r.Run != run || r.Attempt != attempt || r.Hash != hash || r.Path != domain.CodingFile(run) {
		return domain.WriteReceipt{}, domain.BadArtifact
	}
	return r, nil
}

// Dispatch may resend once after a missing receipt. Both sends use the same
// URL and selection; never fall back to the legacy unkeyed POST.
func (c Client) Dispatch(ctx context.Context, key string, sel domain.Selection) (domain.Delivery, error) {
	var d domain.Delivery
	if !domain.ValidRequestKey(key) || sel.Revision < 1 || sel.Revision > 2147483647 || !domain.ValidDigest(sel.Digest) {
		return d, domain.Invalid
	}
	for range 2 {
		b, e := c.call(ctx, "PUT", "/v1/threads/ledger/run-requests/"+key, sel, http.StatusOK)
		if e == nil {
			if q, ok := queued(b, sel); ok {
				return q, nil
			}
		}
		if e != nil && !errors.Is(e, ErrNoReply) && !errors.Is(e, invalidReply) {
			return domain.Delivery{}, e
		}
		if ctx.Err() != nil {
			return domain.Delivery{}, ctx.Err()
		}
	}
	return d, ErrNoReply
}
func (c Client) Value(ctx context.Context, method, path string, body, out any) error {
	b, e := c.Call(ctx, method, path, body)
	if e != nil {
		return e
	}
	return json.Unmarshal(b, out)
}

// DeliveryPath is the ledger inspection endpoint for the given run.
func DeliveryPath(run int) string {
	return fmt.Sprintf("/v1/threads/%s/deliveries/%d", domain.Thread, run)
}

// ReadDelivery gets a complete, successful reply from the inspection endpoint.
func (c Client) ReadDelivery(ctx context.Context, run int) (json.RawMessage, error) {
	return c.call(ctx, http.MethodGet, DeliveryPath(run), nil, http.StatusOK)
}
