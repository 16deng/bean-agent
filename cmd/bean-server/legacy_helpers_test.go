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

func loseFirstReply(t *testing.T, addr string, match func(string) bool, observe ...func([]byte)) *droppedReply {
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
		for _, check := range observe {
			check(b)
		}
		if len(trace.bodies) == 1 {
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
