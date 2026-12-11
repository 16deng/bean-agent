package main

import (
	"context"
	"os"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/followlocal"
	"github.com/16deng/bean-agent/internal/mcp"
)

func serveMCPBridge(c client.Client) error {
	socket := os.Getenv("BEAN_FOLLOW_SOCKET")
	if socket == "" {
		return mcp.Serve(context.Background(), c, os.Stdin, os.Stdout)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var done chan struct{}
	defer func() {
		cancel()
		if done != nil {
			<-done
		}
	}()
	return mcp.ServeWithReady(ctx, c, os.Stdin, os.Stdout, func() {
		done = make(chan struct{})
		go func() {
			defer close(done)
			_ = followlocal.Attach(ctx, socket, c.Token)
		}()
	})
}
