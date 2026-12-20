package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestMain(m *testing.M) {
	if os.Getenv("BEAN_TEST_CLI") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// Give each test a separate schema. The application DSN is deliberately ignored.
func database(t *testing.T) string {
	t.Helper()
	d := os.Getenv("BEAN_TEST_DATABASE_URL")
	if d == "" {
		t.Skip("use sh scripts/test-postgres.sh go test -v ./... for real PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, e := pgx.Connect(ctx, d)
	if e != nil {
		t.Fatal(e)
	}
	name := "ba_" + strings.ToLower(rand.Text())
	ident := pgx.Identifier{name}.Sanitize()
	if _, e = c.Exec(ctx, "CREATE SCHEMA "+ident); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, e := c.Exec(ctx, "DROP SCHEMA "+ident+" CASCADE"); e != nil {
			t.Error(e)
		}
		c.Close(ctx)
	})
	u, e := url.Parse(d)
	if e != nil {
		t.Fatal(e)
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	return u.String()
}

type fixture struct {
	t                            *testing.T
	root, dsn, owner, main, addr string
	worker                       string
	server                       *exec.Cmd
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir(), dsn: database(t), owner: rand.Text() + rand.Text(), main: rand.Text() + rand.Text()}
	f.start()
	t.Cleanup(f.stop)
	return f
}
func (f *fixture) start(extraEnv ...string) {
	f.t.Helper()
	prog, e := os.Executable()
	if e != nil {
		f.t.Fatal(e)
	}
	f.server = exec.CommandContext(f.t.Context(), prog, "serve")
	f.server.Dir = f.root
	f.server.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=127.0.0.1:0", "BEAN_DATABASE_URL=" + f.dsn, "BEAN_OWNER_TOKEN=" + f.owner, "BEAN_MAIN_TOKEN=" + f.main}
	f.server.Env = append(f.server.Env, extraEnv...)
	if f.worker != "" {
		f.server.Env = append(f.server.Env, "BEAN_WORKER_TOKEN="+f.worker, "BEAN_PROJECT_ROOT="+f.root)
		if g, e := exec.LookPath("go"); e == nil {
			f.server.Env = append(f.server.Env, "BEAN_GO="+g)
		}
		if cache, e := os.UserCacheDir(); e == nil {
			f.server.Env = append(f.server.Env, "BEAN_GO_CACHE="+filepath.Join(cache, "go-build"))
		}
	}
	pipe, e := f.server.StderrPipe()
	if e != nil {
		f.t.Fatal(e)
	}
	if e = f.server.Start(); e != nil {
		f.t.Fatal(e)
	}
	line := make(chan string, 1)
	go func() { s, _ := bufio.NewReader(pipe).ReadString('\n'); line <- strings.TrimSpace(s) }()
	select {
	case msg := <-line:
		var ok bool
		f.addr, ok = strings.CutPrefix(msg, "BeanAgent listening on ")
		if !ok {
			f.stop()
			f.t.Fatalf("server startup: %s", msg)
		}
	case <-time.After(10 * time.Second):
		f.stop()
		f.t.Fatal("server startup timeout")
	}
}
func (f *fixture) stop() {
	if f.server != nil && f.server.Process != nil {
		_ = f.server.Process.Kill()
		_ = f.server.Wait()
		f.server = nil
	}
}
func (f *fixture) call(token, want string, args ...string) map[string]any {
	f.t.Helper()
	prog, e := os.Executable()
	if e != nil {
		f.t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(f.t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, prog, args...)
	cmd.Dir = f.root
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + token}
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	e = cmd.Run()
	var v map[string]any
	if json.Unmarshal(out.Bytes(), &v) != nil {
		f.t.Fatalf("%s invalid output: %s %s", args[0], out.String(), stderr.String())
	}
	if (want == "") != (e == nil) || (want != "" && v["error"] != want) {
		f.t.Fatalf("%s: want error %q, got %v %v", args[0], want, v, e)
	}
	return v
}
func TestApprovalFromCLI(t *testing.T) {
	f := setup(t)
	orig := []byte("# 账本导出\n\n金额合计 12.50。\n")
	file := filepath.Join(f.root, domain.Report)
	if e := os.MkdirAll(filepath.Dir(file), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(file, orig, 0600); e != nil {
		t.Fatal(e)
	}
	check := func(approvals, comments float64) {
		t.Helper()
		s := f.call(f.main, "", "status")
		if s["run_count"] != 0.0 || s["approval_count"] != approvals || s["comment_count"] != comments {
			t.Fatalf("unexpected state: %v", s)
		}
		b, e := os.ReadFile(file)
		if e != nil || !bytes.Equal(b, orig) {
			t.Fatalf("report changed: %v", e)
		}
	}
	draft := f.call(f.main, "", "draft", "三月账本导出", "main")
	hash := draft["sha256"].(string)
	spec := domain.Spec{Path: domain.Report, Operation: domain.FirstLine, Title: "三月账本导出", Acceptor: "main"}
	specJSON, _ := json.Marshal(draft["spec"])
	var shown domain.Spec
	if json.Unmarshal(specJSON, &shown) != nil || shown != spec || hash != spec.Digest() || draft["revision"] != 1.0 {
		t.Fatal(draft)
	}
	f.call(f.main, "plan_not_approved", "delegate", "1", hash)
	f.call(f.owner, "", "comment", "同意")
	f.call(f.main, "plan_not_approved", "delegate", "1", hash)
	f.call(f.main, "scope_denied", "approve", "1", hash)
	f.call("unknown", "unauthenticated", "approve", "1", hash)
	f.call(f.owner, "stale_revision", "approve", "1", strings.Repeat("0", 64))
	check(0, 1)
	a := f.call(f.owner, "", "approve", "1", hash)
	if a["approved_by"] != "owner" || a["active"] != true || a["approved_at"] == nil {
		t.Fatal(a)
	}
	f.stop()
	f.start()
	for _, v := range []map[string]any{f.call(f.main, "", "show", "1"), f.call(f.owner, "", "approve", "1", hash)} {
		if v["sha256"] != hash || v["approved_at"] != a["approved_at"] || v["approved_by"] != "owner" || v["active"] != true {
			t.Fatal(v)
		}
	}
	b := f.call(f.main, "", "draft", "四月账本导出", "owner")
	hash2 := b["sha256"].(string)
	f.call(f.main, "plan_not_approved", "delegate", "2", hash2)
	if f.call(f.main, "", "show", "1")["active"] != true {
		t.Fatal("draft revoked existing approval")
	}
	check(1, 1)
	f.call(f.owner, "", "approve", "2", hash2)
	f.call(f.main, "plan_not_approved", "delegate", "1", hash)
	f.call(f.owner, "stale_revision", "approve", "1", hash)
	check(2, 1)
	t.Logf("fixture: original/reopened plan v1=%s actor=owner; report before/after=%s; declined runs=0", hash, domain.Hash(orig))
}
