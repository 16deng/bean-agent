// Command bean-server hosts the BeanAgent control plane and its workflow API.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/control"
	"github.com/16deng/bean-agent/internal/mux"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

const usage = "bean-server serve | mux | qbase | version | init | projects | work-note | devices | worker | mcp"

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

func commandClient(addr string) (client.Client, error) {
	token := os.Getenv("BEAN_TOKEN")
	if token == "" {
		return client.Client{}, errors.New("set BEAN_TOKEN for this client")
	}
	return client.Client{Addr: addr, Token: token}, nil
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	if args[0] == "version" || args[0] == "--version" {
		if len(args) != 1 {
			return errors.New("usage: bean-server version")
		}
		info, _ := debug.ReadBuildInfo()
		return printVersion(os.Stdout, info)
	}
	if args[0] == "serve" {
		a, e := address()
		if e != nil {
			return e
		}
		return serve(a, args[1:]...)
	}
	if args[0] == "mux" {
		return mux.CommandWithControl(args[1:], os.Stdin, os.Stdout, os.Stderr, func() (client.Client, error) {
			addr, err := address()
			if err != nil {
				return client.Client{}, err
			}
			return commandClient(addr)
		})
	}
	if args[0] == "qbase" {
		return runQBase(args[1:], os.Stdout, func() (client.Client, error) {
			addr, err := address()
			if err != nil {
				return client.Client{}, err
			}
			return commandClient(addr)
		})
	}
	if args[0] == "worker" {
		if len(args) > 1 && args[1] == "run-once" {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return runWorkerOnce(ctx, args[2:], os.Stdout)
		}
		if len(args) > 1 && args[1] == "eligible-runs" {
			return listWorkerEligibleRuns(context.Background(), args[2:], os.Stdout)
		}
		if len(args) > 1 && args[1] == "pair" {
			return pairWorker(context.Background(), args[1:], os.Stdin, os.Stdout)
		}
		return errors.New("usage: bean-server worker run-once|eligible-runs|pair ...")
	}
	a, e := address()
	if e != nil {
		return e
	}
	c, e := commandClient(a)
	if e != nil {
		return e
	}
	if args[0] == "mcp" && len(args) == 1 {
		return serveMCPBridge(c)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	switch args[0] {
	case "init":
		return initProject(ctx, c, args[1:], os.Stdout)
	case "projects":
		return listOrGetProjects(ctx, c, args[1:], os.Stdout)
	case "work-note":
		return workNotes(ctx, c, args[1:], os.Stdin, os.Stdout)
	case "devices":
		return manageDevice(ctx, c, args[1:], os.Stdout)
	default:
		return errors.New(usage)
	}
}

func serve(a string, args ...string) error {
	if !validLocalWorkers(args) {
		return errors.New(localWorkerUsage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	initCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	s, e := postgres.Open(initCtx, os.Getenv("BEAN_DATABASE_URL"))
	if e != nil {
		var mismatch *postgres.MigrationDigestError
		if errors.As(e, &mismatch) {
			return mismatch
		}
		return errors.New("cannot initialize BeanAgent database (check service configuration)")
	}
	defer s.Close()
	var host *project.Host
	if path := os.Getenv("BEAN_PROJECT_ROOT"); path != "" {
		host, e = project.Open(path)
		if e != nil {
			return errors.New("cannot open bound project directory")
		}
		defer host.Close()
	}
	mainToken := os.Getenv("BEAN_MAIN_TOKEN")
	admit, e := localWorkflowAdmission(initCtx, s, a, args)
	if e != nil {
		return e
	}
	h, e := control.NewWithWorkflowAdmission(s, os.Getenv("BEAN_OWNER_TOKEN"), mainToken, os.Getenv("BEAN_WORKER_TOKEN"), host, admit)
	if e != nil {
		return e
	}
	if host != nil {
		if e = s.Bind(initCtx, host); e != nil {
			return errors.New("database belongs to a different project or is unavailable")
		}
	}
	srv := http.Server{Addr: a, Handler: http.TimeoutHandler(h, 10*time.Second, "timeout"), ReadTimeout: 10 * time.Second, WriteTimeout: 162 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
	ln, e := net.Listen("tcp", a)
	if e != nil {
		return e
	}
	defer ln.Close()
	go func() { <-ctx.Done(); _ = srv.Close() }()
	fmt.Fprintln(os.Stderr, "BeanAgent listening on", ln.Addr().String())
	lossCtx, cancelLossMonitor := context.WithCancel(ctx)
	lossDone := make(chan struct{})
	go func() {
		defer close(lossDone)
		runWorkflowLossMonitor(lossCtx, s)
	}()
	defer func() {
		cancelLossMonitor()
		<-lossDone
	}()
	if e = srv.Serve(ln); errors.Is(e, http.ErrServerClosed) {
		return nil
	}
	return e
}
