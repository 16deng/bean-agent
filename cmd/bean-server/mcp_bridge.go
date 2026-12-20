package main

import (
	"context"
	"os"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/mcp"
)

func serveMCPBridge(c client.Client) error {
	return mcp.Serve(context.Background(), c, os.Stdin, os.Stdout)
}
