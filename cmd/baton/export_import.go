package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"baton/internal/config"
	"baton/internal/private"
)

func runExport(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	fs.SetOutput(stderr)

	cfgPath := fs.String("config", config.DefaultConfigPath(), "Client config TOML path")
	outPath := fs.String("out", "", "Optional output Markdown file path (writes to stdout if empty)")
	scope := fs.String("scope", "", "Optional scope filter (e.g. global or project:name)")
	since := fs.String("since", "", "Optional time filter (e.g. 7d, 2026-12-01, RFC3339)")
	includeTasks := fs.Bool("include-tasks", false, "Include sanitized task progress summaries")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.LoadClientConfig(*cfgPath)
	if err != nil {
		return err
	}
	backend, localSt, closer, err := private.OpenBackend(cfg, nil)
	if err != nil {
		return err
	}
	defer closer()

	md, count, err := private.ExportMarkdown(ctx, localSt, backend, private.ExportOptions{
		Scope:            strings.TrimSpace(*scope),
		Since:            strings.TrimSpace(*since),
		IncludeTasks:     *includeTasks,
		ExtraRedactTerms: cfg.RedactTerms,
	})
	if err != nil {
		return err
	}

	if target := strings.TrimSpace(*outPath); target != "" {
		resolved := config.ExpandHome(target)
		if err := os.WriteFile(resolved, []byte(md), 0o600); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "exported=%d file=%s\n", count, resolved)
		return nil
	}
	_, err = io.WriteString(stdout, md)
	return err
}

func runImport(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.SetOutput(stderr)

	cfgPath := fs.String("config", config.DefaultConfigPath(), "Client config TOML path")
	filePath := fs.String("file", "", "Markdown file path to import")
	fromStdin := fs.Bool("stdin", false, "Read Markdown content from stdin")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var raw []byte
	var err error
	if *fromStdin || strings.TrimSpace(*filePath) == "" {
		raw, err = io.ReadAll(io.LimitReader(stdin, 2<<20))
		if err != nil {
			return fmt.Errorf("read stdin: %w", err)
		}
	} else {
		raw, err = os.ReadFile(config.ExpandHome(*filePath))
		if err != nil {
			return err
		}
	}

	cfg, err := config.LoadClientConfig(*cfgPath)
	if err != nil {
		return err
	}
	backend, _, closer, err := private.OpenBackend(cfg, nil)
	if err != nil {
		return err
	}
	defer closer()

	imported, skipped, err := private.ImportMarkdownMemories(ctx, backend, string(raw), cfg.RedactTerms)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "imported=%d skipped=%d\n", imported, skipped)
	return nil
}
