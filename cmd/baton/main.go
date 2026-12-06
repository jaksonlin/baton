// Command baton is the single-binary CLI entrypoint for Baton:
//
//	baton serve     Run encrypted RPC server + SQLite store + async digest worker
//	baton daemon    Run unified local client (background sync + 127.0.0.1 UI + /mcp)
//	baton sync      Run background IDE watcher (Antigravity / Cursor) & briefing sync
//	baton mcp       Run local stdio MCP server over encrypted RPC (auto-wakes daemon)
//	baton ui        Open or serve local 127.0.0.1 management UI over encrypted RPC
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
	case "daemon":
		err = runDaemon(ctx, args[1:], stdout, stderr)
	case "pair":
		err = runPair(ctx, args[1:], stdout, stderr)
	case "sync":
		err = runSync(ctx, args[1:], stdout, stderr)
	case "ingest":
		err = runIngest(ctx, args[1:], stdin, stdout, stderr)
	case "mcp":
		err = runMCP(ctx, args[1:], stdin, stdout, stderr)
	case "token":
		err = runToken(ctx, args[1:], stdout, stderr)
	case "export":
		err = runExport(ctx, args[1:], stdout, stderr)
	case "import":
		err = runImport(ctx, args[1:], stdin, stdout, stderr)
	case "ui":
		err = runUI(ctx, args[1:], stdout, stderr)
	case "update":
		err = runUpdate(ctx, args[1:], stdout, stderr)
	case "release":
		err = runRelease(args[1:], stdout, stderr)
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
  daemon    Start unified local client (sync + Web UI + /mcp + /health)
  pair      Pair this device with a Baton server using a code or invite URI
  sync      Start local background watcher + briefing sync
  ingest    Push one sanitized turn directly (hook helper for external CLIs)
  mcp       Start local stdio MCP server for Antigravity / Cursor
  ui        Open or start local 127.0.0.1 console over encrypted RPC
  export    Export sanitized memories to NotebookLM-ready Markdown
  import    Import curated Markdown bullets into active Baton backend
  update    Check and apply encrypted self-update from Baton server
  release   Generate release manifest for baton serve distribution
  token     Manage per-device access tokens (create | list | revoke)
  backup    Create an online SQLite backup (M3)
  version   Print version`)
}
