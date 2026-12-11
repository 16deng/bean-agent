//go:build linux || darwin

package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// The control service has finished committing before the proxy sees its 200.
// Drop the first such response without sending HTTP headers to the client.
type droppedReply struct {
	addr   string
	mu     sync.Mutex
	paths  []string
	bodies [][]byte
}

func loseFirstDispatchReply(t *testing.T, addr string) *droppedReply {
	return loseFirstReply(t, addr, func(path string) bool { return strings.HasPrefix(path, "/v1/threads/ledger/run-requests/") })
}

func loseFirstResultReply(t *testing.T, addr string, beforeDrop ...func([]byte)) *droppedReply {
	return loseFirstReply(t, addr, func(path string) bool {
		return strings.HasPrefix(path, "/v1/runs/") && strings.HasSuffix(path, "/complete")
	}, beforeDrop...)
}

func loseFirstReply(t *testing.T, addr string, match func(string) bool, beforeDrop ...func([]byte)) *droppedReply {
	t.Helper()
	trace := &droppedReply{}
	dst := &url.URL{Scheme: "http", Host: addr}
	proxy := httputil.NewSingleHostReverseProxy(dst)
	drop := errors.New("test discarded committed response")
	proxy.ModifyResponse = func(r *http.Response) error {
		if r.Request.Method != "PUT" || r.StatusCode != 200 || !match(r.Request.URL.Path) {
			return nil
		}
		b, err := io.ReadAll(r.Body)
		r.Body.Close()
		if err != nil {
			return err
		}
		trace.mu.Lock()
		defer trace.mu.Unlock()
		trace.paths = append(trace.paths, r.Request.URL.Path)
		trace.bodies = append(trace.bodies, b)
		if len(trace.bodies) == 1 {
			for _, observe := range beforeDrop {
				observe(b)
			}
			return drop
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		if errors.Is(err, drop) {
			panic(http.ErrAbortHandler)
		}
		http.Error(w, "test proxy failed", http.StatusBadGateway)
	}
	srv := httptest.NewServer(proxy)
	t.Cleanup(srv.Close)
	trace.addr = strings.TrimPrefix(srv.URL, "http://")
	return trace
}

func (x *droppedReply) check(t *testing.T, key string) {
	t.Helper()
	x.mu.Lock()
	defer x.mu.Unlock()
	path := "/v1/threads/ledger/run-requests/" + key
	if len(x.paths) != 2 || x.paths[0] != path || x.paths[1] != path || !bytes.Equal(x.bodies[0], x.bodies[1]) {
		t.Fatalf("unexpected dispatches %v", x.paths)
	}
	t.Logf("discarded then replayed via %s: first=%sreplay=%s", path, x.bodies[0], x.bodies[1])
}

func TestCLIResendsCodingDispatch(t *testing.T) {
	f := codingProject(t)
	sel, _ := codePlan(t, f)
	loss := loseFirstDispatchReply(t, f.addr)
	local := *f
	local.addr = loss.addr
	d := local.call(f.main, "", "delegate", "1", sel.Digest, "--key", "march-fix")
	loss.check(t, "march-fix")
	if d["run_id"] != 1.0 || f.call(f.main, "", "status")["run_count"] != 1.0 {
		t.Fatal("queue receipt disagrees with stored tasks", d)
	}
}
