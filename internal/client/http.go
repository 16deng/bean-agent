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

func (c Client) Call(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	return c.call(ctx, method, path, body, 0)
}

func (c Client) call(ctx context.Context, method, path string, body any, wantStatus int) (json.RawMessage, error) {
	timeout := 10 * time.Second
	if method == "POST" && strings.HasPrefix(path, "/v1/runs/") && strings.HasSuffix(path, "/complete") {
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
	raw, e := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode/100 != 2 {
		if e != nil {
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
	if e != nil || (wantStatus != 0 && res.StatusCode != wantStatus) {
		return nil, noReply
	}
	return raw, nil
}

func queued(d domain.Delivery, sel domain.Selection) bool {
	if d.Run < 1 || d.Issue < 1 || !domain.ValidDigest(d.InputHash) {
		return false
	}
	// An enqueue receipt cannot carry tests, an artifact or an acceptance.
	return d == (domain.Delivery{Thread: domain.Thread, Run: d.Run, Issue: d.Issue, Revision: sel.Revision,
		RunState: "queued", IssueState: "open", WriteState: "pending", InputHash: d.InputHash})
}

// Dispatch may resend once after a missing receipt. Both sends use the same
// URL and selection; never fall back to the legacy unkeyed POST.
func (c Client) Dispatch(ctx context.Context, key string, sel domain.Selection) (domain.Delivery, error) {
	var d domain.Delivery
	if !domain.ValidRequestKey(key) {
		return d, domain.Invalid
	}
	for range 2 {
		b, e := c.call(ctx, "PUT", "/v1/threads/ledger/run-requests/"+key, sel, http.StatusOK)
		if e == nil && json.Unmarshal(b, &d) == nil && queued(d, sel) {
			return d, nil
		}
		if e != nil && !errors.Is(e, noReply) {
			return domain.Delivery{}, e
		}
		if ctx.Err() != nil {
			return domain.Delivery{}, ctx.Err()
		}
		d = domain.Delivery{}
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
