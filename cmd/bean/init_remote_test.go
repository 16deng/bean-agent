package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestRD01ProjectRemotePrivacy(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	const clean = "https://fixture.invalid/repo.git"
	const private = "https://fixture:synthetic@fixture.invalid/repo.git?fixture=synthetic#fragment"
	repo, base := makeGitRepo(t, "registry", "", true)
	config := filepath.Join(repo, ".git", "fixture-remote")
	if err := os.WriteFile(config, []byte("[remote \"origin\"]\nurl = \""+private+"\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "config", "include.path", "fixture-remote")
	out, stderr, err := runBeanCLI(t, f, repo, f.owner, "init")
	var registered domain.Project
	if err != nil || json.Unmarshal([]byte(out), &registered) != nil || registered.GitRemote != clean {
		t.Fatalf("registration did not return the public remote: err=%v stderr=%q", err, stderr)
	}
	c := client.Client{Addr: f.addr, Token: f.owner}
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var stored string
	if err = conn.QueryRow(ctx, "SELECT git_remote FROM bean_projects WHERE project_id=$1", registered.ID).Scan(&stored); err != nil || stored != clean {
		t.Fatal("stored registered remote is not the public URL")
	}
	_, err = c.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: "direct", Name: "direct", GitRemote: private, InitialCommit: base})
	if !errors.Is(err, domain.Invalid) {
		t.Fatal("server accepted a credentialed request")
	}
	// Model a row an older control already stored. Neither read endpoint
	// should disclose its transport credentials.
	if _, err = conn.Exec(ctx, "UPDATE bean_projects SET git_remote=$1 WHERE project_id=$2", private, registered.ID); err != nil {
		t.Fatal(err)
	}
	main := client.Client{Addr: f.addr, Token: f.main}
	p, err := main.Project(ctx, registered.ID)
	if err != nil || p.GitRemote != clean {
		t.Fatal("legacy detail did not remove private fields")
	}
	list, err := main.ListProjects(ctx)
	if err != nil || len(list) != 1 || list[0].GitRemote != clean {
		t.Fatal("legacy list did not remove private fields")
	}
}

func TestRD01DeviceCannotRegister(t *testing.T) {
	f := setup(t)
	owner := client.Client{Addr: f.addr, Token: f.owner}
	ctx := t.Context()
	code, err := owner.PairDevice(ctx, "registry-fixture", 60)
	if err != nil {
		t.Fatal(err)
	}
	pairing, err := client.NewPairing("http://" + f.addr)
	if err != nil {
		t.Fatal(err)
	}
	device, err := pairing.Redeem(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://"+f.addr+"/v1/projects", strings.NewReader(`{"name":"device-fixture","initial_commit":"`+strings.Repeat("a", 40)+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Device "+device.Ticket)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	rows, err := owner.ListProjects(ctx)
	if err != nil || res.StatusCode != http.StatusForbidden || len(rows) != 0 {
		t.Fatalf("device register status=%d rows=%d err=%v", res.StatusCode, len(rows), err)
	}
}
