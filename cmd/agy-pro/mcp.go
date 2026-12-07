package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/Tiggy-Chan/agy-pro/internal/mcpserver"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func cmdMCP(v *vault.Vault, args []string) int {
	for _, a := range args {
		if a == "-h" || a == "--help" {
			fmt.Fprintln(os.Stderr, "Usage: agy-pro mcp  (runs the stdio MCP + MCP Apps server for Antigravity Desktop & CLI)")
			return 0
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := mcpserver.New(v, vault.FindAgyBinary())
	if err := srv.ServeStdio(ctx, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "[agy-pro mcp] error: %v\n", err)
		return 1
	}
	return 0
}
