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
