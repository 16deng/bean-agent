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
var noReply = errors.New("did not receive a complete reply from local BeanAgent control")

const maxReply = 1 << 20

func (c Client) Call(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	return c.call(ctx, method, path, body, 0)
}

func (c Client) call(ctx context.Context, method, path string, body any, wantStatus int) (json.RawMessage, error) {
	timeout := 10 * time.Second
	if (method == "POST" || method == "PUT") && strings.HasPrefix(path, "/v1/runs/") && strings.HasSuffix(path, "/complete") {
		timeout = 160 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var b bytes.Buffer
	if body != nil {
		if e := json.NewEncoder(&b).Encode(body); e != nil {
			return nil, e
		}
	}
	req, e := http.NewRequestWithContext(ctx, method, "http://"+c.Addr+path, &b)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	res, e := httpClient.Do(req)
	if e != nil {
		return nil, noReply
	}
	defer res.Body.Close()
	raw, e := io.ReadAll(io.LimitReader(res.Body, maxReply+1))
	if res.StatusCode/100 != 2 {
		if e != nil || len(raw) > maxReply {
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
	if e != nil || len(raw) > maxReply || (wantStatus != 0 && res.StatusCode != wantStatus) {
		return nil, noReply
	}
	return raw, nil
}

// The enqueue contract has eight fields. Decode each exactly once so a document
// for a later stage (including candidate bytes) cannot masquerade as a receipt.
func queued(raw []byte, sel domain.Selection) (d domain.Delivery, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return d, false
	}
	fields := map[string]any{"thread_id": &d.Thread, "run_id": &d.Run, "issue_id": &d.Issue, "revision": &d.Revision,
		"run_state": &d.RunState, "issue_state": &d.IssueState, "write_state": &d.WriteState, "input_sha256": &d.InputHash}
	for dec.More() {
		k, err := dec.Token()
		name, isString := k.(string)
		v, exists := fields[name]
		if err != nil || !isString || !exists || dec.Decode(v) != nil {
			return d, false
		}
		delete(fields, name)
	}
	tok, err = dec.Token()
	if len(fields) != 0 || err != nil || tok != json.Delim('}') {
		return d, false
	}
	_, err = dec.Token()
	return d, err == io.EOF && d.Thread == domain.Thread && d.Run > 0 && d.Issue > 0 &&
		d.Revision == sel.Revision && d.RunState == "queued" && d.IssueState == "open" &&
		d.WriteState == "pending" && domain.ValidDigest(d.InputHash)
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
		if e != nil && !errors.Is(e, noReply) {
			return domain.Delivery{}, e
		}
		if ctx.Err() != nil {
			return domain.Delivery{}, ctx.Err()
		}
	}
	return d, noReply
}
func (c Client) Value(ctx context.Context, method, path string, body, out any) error {
	b, e := c.Call(ctx, method, path, body)
	if e != nil {
		return e
	}
	return json.Unmarshal(b, out)
}
