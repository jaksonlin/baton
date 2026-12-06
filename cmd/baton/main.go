// Command baton is the single-binary entrypoint for Baton:
//
//	baton serve     Run encrypted RPC server + SQLite store + async digest worker
//	baton sync      Run background IDE watcher (Antigravity / Cursor) & briefing sync
//	baton mcp       Run local stdio MCP server over encrypted RPC
//	baton ui        Run local 127.0.0.1 management UI over encrypted RPC
//	baton token     Manage per-device tokens (create | list | revoke)
//	baton backup    Create an online SQLite backup
//	baton version   Print version information
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stdout)
		return 0
	}

	var err error
	switch args[0] {
	case "version", "-v", "--version":
		fmt.Fprintf(stdout, "baton %s\n", version)
		return 0
	case "help", "-h", "--help":
		printUsage(stdout)
		return 0
	case "serve":
		err = runServe(ctx, args[1:], stdout, stderr)
	case "sync":
		err = runSync(ctx, args[1:], stdout, stderr)
	case "mcp":
		err = runMCP(ctx, args[1:], stdin, stdout, stderr)
	case "token":
		err = runToken(ctx, args[1:], stdout, stderr)
	case "ui":
		fmt.Fprintln(stderr, "baton ui: not yet implemented (planned for M2 — see DESIGN.md)")
		return 2
	case "backup":
		fmt.Fprintln(stderr, "baton backup: not yet implemented (planned for M3 — see DESIGN.md)")
		return 2
	default:
		fmt.Fprintf(stderr, "baton: unknown command %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}

	if err != nil {
		fmt.Fprintf(stderr, "baton %s: %v\n", args[0], err)
		return 2
	}
	return 0
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `baton — cross-device & cross-task Agent memory relay

Usage:
  baton <command> [flags]

Commands:
  serve     Start cloud encrypted RPC server + async digest worker
  sync      Start local background watcher + briefing sync
  mcp       Start local stdio MCP server for Antigravity / Cursor
  token     Manage per-device access tokens (create | list | revoke)
  ui        Start local 127.0.0.1 console over encrypted RPC (M2)
  backup    Create an online SQLite backup (M3)
  version   Print version`)
}
