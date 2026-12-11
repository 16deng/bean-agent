//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestDevicePairingHTTP(t *testing.T) {
	f := titleProject(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	origin := "http://" + f.addr
	for _, token := range []string{f.main, f.worker} {
		c := client.Client{Addr: f.addr, Token: token}
		if _, err := c.PairDevice(ctx, "laptop", 0); !errors.Is(err, domain.Denied) {
			t.Fatal("non-owner could sign or wrong HTTP status")
		}
		if err := c.RevokeDevice(ctx, "laptop"); !errors.Is(err, domain.Denied) {
			t.Fatal("non-owner could revoke or wrong HTTP status")
		}
	}
	if err := owner.RevokeDevice(ctx, "unknown"); !errors.Is(err, domain.Missing) {
		t.Fatal("unknown device did not return 404")
	}
	prog, err := os.Executable()
	if err != nil {
		t.Fatal("could not start the CLI test process")
	}
	issue := exec.CommandContext(ctx, prog, "devices", "pair", "laptop", "300")
	issue.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + f.owner}
	envelope, err := issue.Output()
	if err != nil {
		t.Fatal("owner could not sign")
	}
	p, err := client.DecodePairing(envelope)
	if err != nil || p.Device != "laptop" {
		t.Fatal("bad private envelope")
	}
	parent := t.TempDir()
	state := filepath.Join(parent, "worker")
	var output bytes.Buffer
	args := []string{"pair", "--url", origin, "--state", state}
	pair := exec.CommandContext(ctx, prog, append([]string{"worker"}, args...)...)
	pair.Env = []string{"BEAN_TEST_CLI=1"}
	pair.Stdin, pair.Stdout = bytes.NewReader(envelope), &output
	if pair.Run() != nil {
		t.Fatal("worker could not redeem")
	}
	file := filepath.Join(state, "worker.json")
	for path, mode := range map[string]os.FileMode{state: os.ModeDir | 0700, file: 0600} {
		if st, err := os.Lstat(path); err != nil || st.Mode() != mode {
			t.Fatal("incorrect state permissions or type")
		}
	}
	entries, err := os.ReadDir(state)
	if err != nil || len(entries) != 1 || entries[0].Name() != "worker.json" {
		t.Fatal("unexpected state residue")
	}
	raw, err := os.ReadFile(file)
	var session domain.DeviceSession
	if err != nil || json.Unmarshal(raw, &session) != nil || session.Thread != domain.Thread || session.Device != "laptop" || !domain.ValidDigest(session.Ticket) || bytes.Contains(raw, []byte(p.Code)) {
		t.Fatal("invalid local identity")
	}
	var status map[string]string
	if json.Unmarshal(output.Bytes(), &status) != nil || len(status) != 3 || status["device"] != "laptop" || status["thread_id"] != domain.Thread || status["path"] != file || bytes.Contains(output.Bytes(), []byte(p.Code)) || bytes.Contains(output.Bytes(), []byte(session.Ticket)) {
		t.Fatal("invalid worker confirmation")
	}
	if pairWorker(ctx, args, bytes.NewReader(envelope), &output) == nil {
		t.Fatal("existing state was accepted")
	}
	if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, raw) {
		t.Fatal("existing state changed")
	}
	failed := filepath.Join(parent, "failed")
	args[4] = failed
	output.Reset()
	if err := pairWorker(ctx, args, bytes.NewReader(envelope), &output); !errors.Is(err, domain.InvalidPairing) || output.Len() != 0 {
		t.Fatal("replay did not fail silently on stdout")
	}
	if _, err := os.Lstat(failed); !os.IsNotExist(err) {
		t.Fatal("failed redemption left local state")
	}
	if _, err := owner.PairDevice(ctx, "laptop", 0); !errors.Is(err, domain.AlreadyPaired) {
		t.Fatal("active device did not return 409")
	}
	for _, endpoint := range []struct{ method, path string }{
		{"GET", "/v1/threads/ledger"},
		{"POST", "/v1/pairings"},
		{"POST", "/v1/devices/laptop/revoke"},
	} {
		req, err := http.NewRequestWithContext(ctx, endpoint.method, origin+endpoint.path, nil)
		if err != nil {
			t.Fatal("could not construct management request")
		}
		req.Header.Set("Authorization", "Device "+session.Ticket)
		res, err := (&http.Client{Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
		if err != nil {
			t.Fatal("management request failed")
		}
		res.Body.Close()
		if res.StatusCode != 403 {
			t.Fatal("device was not denied management access")
		}
	}
	d, err := client.NewDeviceClient(origin, session.Ticket)
	if err != nil {
		t.Fatal("could not initialize device client")
	}
	h := plan(t, f, true)
	f.call(f.main, "", "delegate", "1", h)
	claim, err := d.Claim(ctx, 1)
	var work struct {
		Attempt   string `json:"attempt_id"`
		InputHash string `json:"input_sha256"`
	}
	if err != nil || json.Unmarshal(claim, &work) != nil || !domain.ValidRequestKey(work.Attempt) || work.InputHash != domain.Hash([]byte(before)) {
		t.Fatal("active device did not claim selected work")
	}
	// The old worker caller still works and is not a paired identity.
	legacy := client.Client{Addr: f.addr, Token: f.worker}
	if _, err := legacy.Call(ctx, "POST", "/v1/runs/1/start", map[string]string{"sha256": work.InputHash}); err != nil {
		t.Fatal("legacy worker could not start claimed work")
	}
	candidate := []byte(after)
	for _, want := range []string{"applied", "already_applied"} {
		if receipt, err := d.Report(ctx, 1, work.Attempt, expectedHash, candidate); err != nil || receipt.State != want {
			t.Fatal("unexpected attempt result receipt")
		}
	}
	delivery := f.call(f.main, "", "delivery", "1")
	for range 2 {
		if manageDevice(ctx, owner, []string{"revoke", "laptop"}, &output) != nil {
			t.Fatal("owner revoke failed")
		}
	}
	if _, err := d.Claim(ctx, 1); !errors.Is(err, domain.InvalidDeviceTicket) {
		t.Fatal("revoked ticket reached claim")
	}
	if _, err := d.Report(ctx, 1, work.Attempt, expectedHash, candidate); !errors.Is(err, domain.InvalidDeviceTicket) {
		t.Fatal("revoked ticket reached repeated result")
	}
	a, _ := json.Marshal(delivery)
	b, _ := json.Marshal(f.call(f.main, "", "delivery", "1"))
	if !bytes.Equal(a, b) {
		t.Fatal("denied operations changed delivery")
	}
}

func TestDeviceSecretResponsesAreNotCached(t *testing.T) {
	f := titleProject(t)
	httpClient := &http.Client{Transport: &http.Transport{}}
	defer httpClient.CloseIdleConnections()
	post := func(path, owner string, body []byte) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+f.addr+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal("could not construct request")
		}
		if owner != "" {
			req.Header.Set("Authorization", "Bearer "+owner)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal("device authorization request failed")
		}
		t.Cleanup(func() { resp.Body.Close() })
		if resp.StatusCode != http.StatusCreated || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s returned HTTP %d without the expected authorization receipt and no-store header", path, resp.StatusCode)
		}
		return resp
	}
	issued := post("/v1/pairings", f.owner, []byte(`{"device":"separate-device"}`))
	var envelope domain.PairCode
	if json.NewDecoder(issued.Body).Decode(&envelope) != nil || !domain.ValidDigest(envelope.Code) {
		t.Fatal("issuance did not return a valid private envelope")
	}
	body, err := json.Marshal(map[string]string{"code": envelope.Code})
	if err != nil {
		t.Fatal("could not encode private redemption request")
	}
	redeemed := post("/v1/pairings/redeem", "", body)
	var session domain.DeviceSession
	if json.NewDecoder(redeemed.Body).Decode(&session) != nil || !domain.ValidDigest(session.Ticket) {
		t.Fatal("redemption did not return a private device ticket")
	}
	t.Log("issue and redeem each returned HTTP 201 with Cache-Control: no-store")
}
