package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"time"

	"github.com/16deng/bean-agent/internal/control"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

const usage = "bean serve | draft TITLE main|owner | show REV | approve REV SHA256 | comment TEXT | delegate REV SHA256 | status"

func main() {
	if e := run(os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
func address() (string, error) {
	a := os.Getenv("BEAN_ADDR")
	if a == "" {
		a = "127.0.0.1:8389"
	}
	host, _, e := net.SplitHostPort(a)
	if e != nil || !net.ParseIP(host).IsLoopback() {
		return "", errors.New("BEAN_ADDR must be a loopback IP and port")
	}
	return a, nil
}
func run(args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	a, e := address()
	if e != nil {
		return e
	}
	if len(args) == 1 && args[0] == "serve" {
		return serve(a)
	}
	token := os.Getenv("BEAN_TOKEN")
	if token == "" {
		return errors.New("set BEAN_TOKEN for this client")
	}
	method, path, body, e := request(args)
	if e != nil {
		return e
	}
	var b bytes.Buffer
	if body != nil {
		if e = json.NewEncoder(&b).Encode(body); e != nil {
			return e
		}
	}
	req, e := http.NewRequest(method, "http://"+a+path, &b)
	if e != nil {
		return e
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		return errors.New("cannot reach local BeanAgent control")
	}
	defer res.Body.Close()
	_, e = io.Copy(os.Stdout, io.LimitReader(res.Body, 1<<20))
	if e != nil {
		return e
	}
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("request failed (HTTP %d)", res.StatusCode)
	}
	return nil
}
func request(args []string) (string, string, any, error) {
	base := "/v1/plans/ledger/revisions"
	switch args[0] {
	case "draft":
		if len(args) == 3 {
			return "POST", base, domain.Spec{Path: domain.Report, Operation: domain.FirstLine, Title: args[1], Acceptor: args[2]}, nil
		}
	case "show", "approve", "delegate":
		if len(args) != 2 && len(args) != 3 {
			break
		}
		n, e := postgres.Revision(args[1])
		if e != nil {
			return "", "", nil, e
		}
		p := base + "/" + url.PathEscape(args[1])
		if args[0] == "show" && len(args) == 2 {
			return "GET", p, nil, nil
		}
		if args[0] == "approve" && len(args) == 3 {
			return "POST", p + "/approve", map[string]string{"sha256": args[2]}, nil
		}
		if args[0] == "delegate" && len(args) == 3 {
			return "POST", "/v1/runs", domain.Selection{Revision: n, Digest: args[2]}, nil
		}
	case "comment":
		if len(args) == 2 {
			return "POST", "/v1/threads/ledger/comments", map[string]string{"body": args[1]}, nil
		}
	case "status":
		if len(args) == 1 {
			return "GET", "/v1/threads/ledger", nil, nil
		}
	}
	return "", "", nil, errors.New(usage)
}
func serve(a string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	initCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	s, e := postgres.Open(initCtx, os.Getenv("BEAN_DATABASE_URL"))
	if e != nil {
		return errors.New("cannot initialize BeanAgent database (check service configuration)")
	}
	defer s.Close()
	h, e := control.New(s, os.Getenv("BEAN_OWNER_TOKEN"), os.Getenv("BEAN_MAIN_TOKEN"))
	if e != nil {
		return e
	}
	srv := http.Server{Addr: a, Handler: http.TimeoutHandler(h, 10*time.Second, "timeout"), ReadTimeout: 10 * time.Second, WriteTimeout: 12 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
	ln, e := net.Listen("tcp", a)
	if e != nil {
		return e
	}
	go func() { <-ctx.Done(); _ = srv.Close() }()
	fmt.Fprintln(os.Stderr, "BeanAgent listening on", ln.Addr().String())
	if e = srv.Serve(ln); errors.Is(e, http.ErrServerClosed) {
		return nil
	}
	return e
}
