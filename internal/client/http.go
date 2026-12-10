// Package client connects a single authenticated local client to the control service.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	if e != nil {
		return nil, noReply
	}
	if res.StatusCode/100 != 2 {
		var f struct {
			Error domain.Fault `json:"error"`
		}
		if json.Unmarshal(raw, &f) == nil && f.Error != "" {
			return raw, f.Error
		}
		return nil, errors.New("invalid BeanAgent error response")
	}
	return raw, nil
}

// Dispatch may resend once after a missing receipt. Both sends use the same
// URL and selection; never fall back to the legacy unkeyed POST.
func (c Client) Dispatch(ctx context.Context, key string, sel domain.Selection) (domain.Delivery, error) {
	var d domain.Delivery
	if !domain.ValidRequestKey(key) {
		return d, domain.Invalid
	}
	for range 2 {
		b, e := c.Call(ctx, "PUT", "/v1/threads/ledger/run-requests/"+key, sel)
		if e == nil && json.Unmarshal(b, &d) == nil &&
			d.Thread == domain.Thread && d.Run > 0 && d.Issue > 0 && d.Revision == sel.Revision &&
			d.RunState == "queued" && d.IssueState == "open" && d.WriteState == "pending" && domain.ValidDigest(d.InputHash) {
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
