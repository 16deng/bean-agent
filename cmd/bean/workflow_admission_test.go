//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/16deng/bean-agent/internal/workerengine"
	"github.com/16deng/bean-agent/internal/workspace"
)

func TestServeLocalWorkerOptions(t *testing.T) {
	for _, value := range []string{"", "--local-execute A dev", "--local-review B audit", "--local-review B audit --local-execute A dev"} {
		var args []string
		if value != "" {
			args = strings.Fields("--repo repo --project p " + value)
		}
		if !validLocalWorkers(args) {
			t.Fatal("valid local worker arguments rejected")
		}
	}
	for _, value := range []string{"--repo repo", "--project p --local-execute A dev", "--repo repo --project p --local-execute A", "--repo repo --project p --local-execute A dev --local-execute B dev", "--repo repo --project p --local-review B bad/role", "--repo repo --project p --local-unknown A dev", "--repo repo --project p --local-execute A dev --harness any"} {
		if validLocalWorkers(strings.Fields(value)) {
			t.Fatalf("accepted %s", value)
		}
	}
	if admit, err := localWorkflowAdmission(t.Context(), nil, "", nil); err != nil || admit != nil {
		t.Fatal("ordinary service must deny workflow admission")
	}
}

func TestServeLocalWorkerEnrollment(t *testing.T) {
	ctx := t.Context()
	f := setup(t)
	repo, _ := makeGitRepo(t, "local-workflow", "", true)
	out, _, err := runBeanCLI(t, f, repo, f.owner, "init")
	var project domain.Project
	if err != nil || json.Unmarshal([]byte(out), &project) != nil || !domain.ValidProjectID(project.ID) {
		t.Fatal("registration failed")
	}
	owner := client.Client{Addr: f.addr, Token: f.owner}
	pair := func(name string) (string, domain.DeviceSession) {
		t.Helper()
		code, err := owner.PairDevice(ctx, name, 0)
		if err != nil {
			t.Fatal("device issuance failed")
		}
		raw, _ := json.Marshal(code)
		state := filepath.Join(t.TempDir(), "paired")
		if err := pairWorker(ctx, []string{"pair", "--url", "http://" + f.addr, "--state", state}, bytes.NewReader(raw), io.Discard); err != nil {
			t.Fatal("device pairing failed")
		}
		session, err := workerengine.LoadSession(state)
		if err != nil {
			t.Fatal(err)
		}
		return state, session
	}
	state, device := pair("executor")
	review, reviewer := pair("reviewer")
	s, err := postgres.Open(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	args := []string{"--repo", repo, "--project", project.ID, "--local-execute", state, "developer", "--local-review", review, "audit"}
	deny := func(args []string, addr string) {
		t.Helper()
		if admit, err := localWorkflowAdmission(ctx, s, addr, args); err == nil || admit != nil {
			t.Fatal("invalid enrollment returned a policy")
		}
	}
	deny(args, "127.0.0.1:0")
	for index, value := range map[int]string{1: t.TempDir(), 3: "another", 5: t.TempDir(), 8: state} {
		bad := slices.Clone(args)
		bad[index] = value
		deny(bad, f.addr)
	}
	stale := device
	stale.Generation = reviewer.Generation
	if s.CheckWorkflowDevice(ctx, stale) != domain.InvalidDeviceTicket {
		t.Fatal("accepted another generation")
	}
	if err := workspace.ProbeWorkflowCommand(ctx); err != nil {
		deny(args, f.addr)
		t.Log("isolation unavailable, checked refusal only")
	} else {
		admit, err := localWorkflowAdmission(ctx, s, f.addr, args)
		if err != nil || admit == nil {
			t.Fatal("verified isolation refused")
		}
		allow := domain.WorkflowClaimScope{ProjectID: project.ID, Device: device.Device, Generation: device.Generation, Harness: "command", Role: "developer", Kind: "execute"}
		audit := domain.WorkflowClaimScope{ProjectID: project.ID, Device: reviewer.Device, Generation: reviewer.Generation, Harness: "command", Role: "audit", Kind: "review"}
		if !admit(allow) || !admit(audit) {
			t.Fatal("authorized scope rejected")
		}
		for i := 0; i < 6; i++ {
			bad := allow
			fields := []*string{&bad.ProjectID, &bad.Device, &bad.Generation, &bad.Harness, &bad.Role, &bad.Kind}
			*fields[i] = "changed"
			if admit(bad) {
				t.Fatalf("admitted mismatched field %d", i)
			}
		}
	}
	if err := owner.RevokeDevice(ctx, device.Device, device.Generation); err != nil {
		t.Fatal("revocation failed")
	}
	deny(args, f.addr)
}
