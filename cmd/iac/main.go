// Command iac is the developer CLI and local MCP server.
// See specs/001-speculative-plan-platform/contracts/cli-mcp.md. The logic lives in
// internal/cli; this file only wires it to the process.
package main

import (
	"context"
	"os"
	"os/signal"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
)

// version is set at release time with -ldflags.
var version = "dev"

func main() {
	// Interrupting stops the CLI only; the run keeps going on the server.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	app := &cli.App{Version: version}
	code := app.Run(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}
