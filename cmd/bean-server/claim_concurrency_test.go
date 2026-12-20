//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestConcurrentWorkerClaim(t *testing.T) {
	f := codingProject(t)
	sel, plan := codePlan(t, f)
	ctx := t.Context()
	mainClient := client.Client{Addr: f.addr, Token: f.main}
	var queued domain.Delivery
	if err := mainClient.Value(ctx, "POST", "/v1/runs", sel, &queued); err != nil {
		t.Fatal(err)
	}
	if queued.Run < 1 || queued.RunState != "queued" || queued.Attempt != "" || queued.InputHash != domain.Hash(coding.Baseline) {
		t.Fatalf("unexpected enqueue receipt: %+v", queued)
	}

	base := fmt.Sprintf("http://%s/v1/runs/%d/", f.addr, queued.Run)
	post := func(c *http.Client, action string, body, out any) (int, error) {
		var data bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&data).Encode(body); err != nil {
				return 0, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+action, &data)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+f.worker)
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		return resp.StatusCode, json.NewDecoder(resp.Body).Decode(out)
	}

	type claimReply struct {
		domain.Work
		Error string `json:"error"`
	}
	var claims [12]struct {
		client *http.Client
		reply  claimReply
		status int
		err    error
	}
	var ready, done sync.WaitGroup
	start := make(chan struct{})
	ready.Add(len(claims))
	for i := range claims {
		c := &claims[i]
		// Separate local HTTP clients and connections, all with the fixture's worker role.
		c.client = &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		t.Cleanup(c.client.CloseIdleConnections)
		done.Go(func() {
			ready.Done()
			<-start
			c.status, c.err = post(c.client, "claim", nil, &c.reply)
		})
	}
	ready.Wait()
	close(start)
	done.Wait()

	winner, rejected := -1, 0
	for i, c := range claims {
		if c.err != nil {
			t.Fatalf("client %d claim: %v", i, c.err)
		}
		switch c.status {
		case http.StatusOK:
			if winner >= 0 {
				t.Fatalf("clients %d and %d both claimed Run %d", winner, i, queued.Run)
			}
			winner = i
			w := c.reply
			if w.Error != "" || w.Run != queued.Run || !domain.ValidRequestKey(w.Attempt) || w.Spec != plan.Spec ||
				w.InputHash != queued.InputHash || !bytes.Equal(w.Input, coding.Baseline) {
				t.Fatalf("client %d received invalid work for Run %d: %+v", i, queued.Run, w)
			}
		case http.StatusConflict:
			if c.reply.Error != "invalid_state" || c.reply.Attempt != "" || c.reply.Run != 0 || len(c.reply.Input) != 0 {
				t.Fatalf("client %d received unexpected conflict: %+v", i, c.reply)
			}
			rejected++
		default:
			t.Fatalf("client %d received HTTP %d: %+v", i, c.status, c.reply)
		}
	}
	if winner < 0 || rejected != len(claims)-1 {
		t.Fatalf("expected one winner and %d conflicts, got winner=%d conflicts=%d", len(claims)-1, winner, rejected)
	}

	w := claims[winner].reply
	var preparing domain.Delivery
	if err := mainClient.Value(ctx, "GET", fmt.Sprintf("/v1/threads/ledger/deliveries/%d", w.Run), nil, &preparing); err != nil {
		t.Fatal(err)
	}
	if preparing.Run != w.Run || preparing.Attempt != w.Attempt || preparing.RunState != "preparing" {
		t.Fatalf("control disagrees with winning attempt %s: %+v", w.Attempt, preparing)
	}
	var running domain.Delivery
	status, err := post(claims[winner].client, "start", map[string]string{"sha256": w.InputHash}, &running)
	if err != nil || status != http.StatusOK || running.Run != w.Run || running.Attempt != w.Attempt || running.RunState != "running" {
		t.Fatalf("winner start: HTTP %d, %+v, %v", status, running, err)
	}

	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var state, attempt string
	var runs, queuedEvents, startedEvents int
	err = db.QueryRow(ctx, `SELECT state, attempt_id, (SELECT count(*) FROM bean_runs),
		(SELECT count(*) FROM bean_events WHERE run_id=$1 AND kind='queued'),
		(SELECT count(*) FROM bean_events WHERE run_id=$1 AND kind='started')
		FROM bean_runs WHERE id=$1`, w.Run).Scan(&state, &attempt, &runs, &queuedEvents, &startedEvents)
	if err != nil || state != "running" || attempt != w.Attempt || runs != 1 || queuedEvents != 1 || startedEvents != 1 {
		t.Fatalf("database: state=%s attempt=%q runs=%d queued=%d started=%d err=%v", state, attempt, runs, queuedEvents, startedEvents, err)
	}
	fileIs(t, f.root, coding.Path, string(coding.Baseline))
	t.Logf("Run %d: client %d received attempt %s, %d conflicts (invalid_state), runs=%d queued=%d started=%d, original SHA-256 %s",
		w.Run, winner, attempt, rejected, runs, queuedEvents, startedEvents, w.InputHash)
}
