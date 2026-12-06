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
	"fmt"
	"io"
	"os"
)

var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stdout)
		return 0
	}

	switch args[0] {
	case "version", "-v", "--version":
		fmt.Fprintf(stdout, "baton %s\n", version)
		return 0
	case "help", "-h", "--help":
		printUsage(stdout)
		return 0
	case "serve", "sync", "mcp", "token":
		fmt.Fprintf(stderr, "baton %s: not yet implemented (planned for M1 — see DESIGN.md)\n", args[0])
		return 2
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
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `baton — cross-device & cross-task Agent memory relay

Usage:
  baton <command> [flags]

Commands:
  serve     Start cloud encrypted RPC server + async digest worker (M1)
  sync      Start local background watcher + briefing sync (M1)
  mcp       Start local stdio MCP server for Antigravity / Cursor (M1)
  ui        Start local 127.0.0.1 console over encrypted RPC (M2)
  token     Manage per-device access tokens (M1)
  backup    Create an online SQLite backup (M3)
  version   Print version`)
}
