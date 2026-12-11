package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/terminal"
)

const nativeSessionsPath = "/v1/threads/ledger/native-sessions"

type nativeExit int

func (e nativeExit) Error() string { return fmt.Sprintf("native child exited with status %d", e) }

func nativeRun(args []string) error {
	if len(args) < 4 || args[0] != "--cli" || args[2] != "--" || !filepath.IsAbs(args[3]) {
		return fmt.Errorf("usage: bean native-run --cli LABEL -- /absolute/program [args...]")
	}
	// Reuse the ledger's label validation before doing any I/O.
	o := domain.NativeObservation{Kind: "ready", CLI: args[1], PID: 1}
	if err := o.Validate("native-" + strings.Repeat("0", 64)); err != nil {
		return err
	}
	for _, arg := range args[3:] {
		if strings.ContainsRune(arg, 0) {
			return domain.Invalid
		}
	}
	a, err := address()
	if err != nil {
		return err
	}
	token := os.Getenv("BEAN_TOKEN")
	if token == "" {
		return fmt.Errorf("set BEAN_TOKEN for this client")
	}
	c := client.Client{Addr: a, Token: token}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return fmt.Errorf("generate native launch ID: %w", err)
	}
	id := "native-" + hex.EncodeToString(key[:])
	path := nativeSessionsPath + "/" + id

	preflight := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var authority struct {
			Allowed bool `json:"allowed"`
		}
		if err := c.Value(ctx, http.MethodGet, nativeSessionsPath+"/observation-authority", nil, &authority); err != nil {
			return fmt.Errorf("native launch authority not confirmed; child not started: %w", err)
		}
		if !authority.Allowed {
			return fmt.Errorf("native launch authority not confirmed; child not started")
		}
		return nil
	}
	send := func(n domain.NativeObservation) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var receipt domain.NativeSession
		err := c.Value(ctx, http.MethodPut, path, n, &receipt)
		if err == nil && (receipt.LaunchID != id || receipt.PID != n.PID || receipt.CLI != n.CLI || receipt.ReadyAt.IsZero() ||
			(n.Kind == "ready" && (receipt.ExitedAt != nil || receipt.ExitCode != nil)) ||
			(n.Kind == "exit" && (receipt.ExitedAt == nil || receipt.ExitedAt.IsZero() || receipt.ExitCode == nil || *receipt.ExitCode != *n.ExitCode))) {
			err = domain.BadArtifact
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: native %s receipt not confirmed (%s): %v\n", n.Kind, id, err)
		}
	}
	code, err := terminal.RunNative(args[3:], preflight, func(pid int) {
		o.PID = pid
		send(o)
	}, func(code int) {
		o.Kind, o.ExitCode = "exit", &code
		send(o)
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return nativeExit(code)
	}
	return nil
}
