//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/workerengine"
)

func TestWorkerPairStatePath(t *testing.T) {
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := domain.DeviceSession{Device: "fixture", Thread: domain.Thread,
		Ticket: domain.Hash([]byte("synthetic ticket")), Generation: domain.Hash([]byte("synthetic generation"))}
	envelope, err := json.Marshal(domain.PairCode{Device: want.Device, Generation: want.Generation, Code: domain.Hash([]byte("synthetic code"))})
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/pairings/redeem" {
			t.Error("unexpected pairing request")
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(want)
	}))
	defer server.Close()

	for _, tc := range []struct {
		name, state, expected string
	}{
		{"ordinary", "./真 目录//中文 状态/.", "真 目录/中文 状态"},
		{"relative", "入口/../中文 状态", "真 目录/中文 状态"},
		{"absolute", "入口/../中文 状态/", "真 目录/中文 状态"},
		{"occupied", "入口/../中文 状态", ""},
		{"missing", "不存在/../中文 状态", ""},
		{"dangling", "断 链/../中文 状态", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			if err := os.MkdirAll("真 目录/下一层", 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("真 目录/下一层", "入口"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("不存在", "断 链"); err != nil {
				t.Fatal(err)
			}
			if tc.name == "occupied" {
				if err := os.Mkdir("真 目录/中文 状态", 0700); err != nil {
					t.Fatal(err)
				}
			}
			state := tc.state
			if tc.name == "absolute" {
				state = root + "/" + state // filepath.Join would remove 入口/.. before the CLI sees it.
			}
			before := requests.Load()
			cmd := exec.CommandContext(t.Context(), prog, "worker", "pair", "--url", server.URL, "--state", state)
			cmd.Env = []string{"BEAN_TEST_CLI=1"}
			cmd.Stdin = bytes.NewReader(envelope)
			out, err := cmd.Output()
			if _, statErr := os.Lstat("中文 状态"); !os.IsNotExist(statErr) {
				t.Error("state created under the lexically cleaned parent")
			}
			if tc.expected == "" {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(out) != 0 || requests.Load() != before {
					t.Fatal("invalid state must fail before redemption without a receipt")
				}
				if tc.name == "occupied" {
					if entries, err := os.ReadDir("真 目录/中文 状态"); err != nil || len(entries) != 0 {
						t.Fatal("existing state was changed")
					}
				}
				return
			}
			if err != nil || requests.Load() != before+1 {
				t.Fatal("pairing did not redeem exactly once")
			}
			var receipt map[string]string
			if json.Unmarshal(out, &receipt) != nil || len(receipt) != 3 || receipt["device"] != want.Device || receipt["thread_id"] != want.Thread {
				t.Fatal("invalid worker receipt")
			}
			expected := filepath.Join(tc.expected, workerengine.SessionFile)
			if tc.name == "ordinary" && receipt["path"] != expected {
				t.Fatal("ordinary pairing receipt no longer uses a clean path")
			}
			file, fileErr := os.Stat(expected)
			reported, pathErr := os.Stat(receipt["path"])
			if fileErr != nil || pathErr != nil || !os.SameFile(file, reported) {
				t.Fatal("receipt did not identify the file under the requested parent")
			}
			if got, err := workerengine.LoadSession(state); err != nil || got != want {
				t.Fatal("could not reload worker identity using the original state path")
			}
		})
	}
}

func TestDevicePairingHTTP(t *testing.T) {
	f := titleProject(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	origin := "http://" + f.addr
	unknownGeneration := domain.Hash([]byte("unissued generation"))
	for _, token := range []string{f.main, f.worker} {
		c := client.Client{Addr: f.addr, Token: token}
		if _, err := c.PairDevice(ctx, "laptop", 0); !errors.Is(err, domain.Denied) {
			t.Fatal("non-owner could sign or wrong HTTP status")
		}
		if err := c.RevokeDevice(ctx, "laptop", unknownGeneration); !errors.Is(err, domain.Denied) {
			t.Fatal("non-owner could revoke or wrong HTTP status")
		}
	}
	if err := owner.RevokeDevice(ctx, "unknown", unknownGeneration); !errors.Is(err, domain.Missing) {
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
	if err != nil || json.Unmarshal(raw, &session) != nil || session.Thread != domain.Thread || session.Device != "laptop" || session.Generation != p.Generation || !domain.ValidDigest(session.Ticket) || session.Ticket == p.Generation || bytes.Contains(raw, []byte(p.Code)) {
		t.Fatal("invalid local identity")
	}
	if loaded, err := workerengine.LoadSession(state); err != nil || loaded != session {
		t.Fatal("saved identity could not be loaded")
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
		if res.StatusCode != http.StatusForbidden {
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
	if _, err := d.Start(ctx, 1, work.Attempt, domain.Hash([]byte("unexpected input"))); err == nil {
		t.Fatal("device started work with the wrong expected input digest")
	}
	if _, err := d.Start(ctx, 1, work.Attempt+"-different", work.InputHash); err == nil {
		t.Fatal("device started work with a different attempt identity")
	}
	if started, err := d.Start(ctx, 1, work.Attempt, work.InputHash); err != nil || started.Attempt != work.Attempt {
		t.Fatal("paired ticket did not start the claimed work")
	}
	candidate := []byte(after)
	for _, want := range []string{"applied", "already_applied"} {
		if receipt, err := d.Report(ctx, 1, work.Attempt, expectedHash, candidate); err != nil || receipt.State != want {
			t.Fatal("unexpected attempt result receipt")
		}
	}
	// Probe the legacy POST complete route independently. Its body validation
	// must be reached with the old Bearer credential, without changing delivery.
	legacyHTTP := &http.Client{Transport: &http.Transport{}}
	defer legacyHTTP.CloseIdleConnections()
	for _, probe := range []struct {
		token string
		want  int
	}{{f.worker, http.StatusBadRequest}, {f.main, http.StatusForbidden}} {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/v1/runs/1/complete", bytes.NewBufferString(`{"unexpected":true}`))
		if err != nil {
			t.Fatal("could not construct legacy auth probe")
		}
		req.Header.Set("Authorization", "Bearer "+probe.token)
		res, err := legacyHTTP.Do(req)
		if err != nil {
			t.Fatal("legacy auth probe failed")
		}
		res.Body.Close()
		if res.StatusCode != probe.want {
			t.Fatal("legacy worker route did not preserve its authorization boundary")
		}
	}
	delivery := f.call(f.main, "", "delivery", "1")
	for range 2 {
		if manageDevice(ctx, owner, []string{"revoke", "laptop", p.Generation}, &output) != nil {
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
	next, err := owner.PairDevice(ctx, "laptop", 0)
	if err != nil || next.Generation == p.Generation {
		t.Fatal("replacement issuance did not rotate the generation")
	}
	if err := owner.RevokeDevice(ctx, "laptop", p.Generation); err != nil {
		t.Fatal("old generation was not found with newer invite pending")
	}
	pairing, err := client.NewPairing(origin)
	if err != nil {
		t.Fatal("could not initialize replacement pairing")
	}
	replacement, err := pairing.Redeem(ctx, next)
	if err != nil || replacement.Generation != next.Generation {
		t.Fatal("old revoke prevented replacement redemption")
	}
	if err := owner.RevokeDevice(ctx, "laptop", p.Generation); err != nil {
		t.Fatal("old generation was not found with newer ticket active")
	}
	if err := owner.RevokeDevice(ctx, "laptop", unknownGeneration); !errors.Is(err, domain.Missing) {
		t.Fatal("unknown generation for a known alias did not return 404")
	}
	alias, err := owner.PairDevice(ctx, "other-laptop", 0)
	if err != nil {
		t.Fatal("could not issue invite for the other alias")
	}
	if err := owner.RevokeDevice(ctx, "other-laptop", next.Generation); !errors.Is(err, domain.Missing) {
		t.Fatal("cross-alias generation did not return 404")
	}
	if _, err := pairing.Redeem(ctx, alias); err != nil {
		t.Fatal("cross-alias revoke changed the other pending invite")
	}
	active, err := client.NewDeviceClient(origin, replacement.Ticket)
	if err != nil {
		t.Fatal("could not initialize replacement device client")
	}
	if receipt, err := active.Report(ctx, 1, work.Attempt, expectedHash, candidate); err != nil || receipt.State != "already_applied" {
		t.Fatal("replacement ticket did not remain active after old revoke replay")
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
	if json.NewDecoder(issued.Body).Decode(&envelope) != nil || !domain.ValidDigest(envelope.Code) || !domain.ValidDigest(envelope.Generation) || envelope.Generation == envelope.Code {
		t.Fatal("issuance did not return a valid private envelope")
	}
	body, err := json.Marshal(map[string]string{"code": envelope.Code})
	if err != nil {
		t.Fatal("could not encode private redemption request")
	}
	redeemed := post("/v1/pairings/redeem", "", body)
	var session domain.DeviceSession
	if json.NewDecoder(redeemed.Body).Decode(&session) != nil || !domain.ValidDigest(session.Ticket) || session.Generation != envelope.Generation || session.Ticket == session.Generation {
		t.Fatal("redemption did not return a private device ticket")
	}
	t.Log("issue and redeem each returned HTTP 201 with Cache-Control: no-store")
}
