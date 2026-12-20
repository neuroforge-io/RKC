package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/neuroforge-io/RKC/internal/audit"
)

func runAudit(args []string) error {
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dir := fs.String("dir", ".rkc", "generated RKC output directory")
	database := fs.String("database", "", "durable SQLite store (mutually exclusive with --dir)")
	snapshotID := fs.String("snapshot", "", "SQLite snapshot ID")
	repositoryID := fs.String("repository", "", "SQLite repository ID; selects its current snapshot")
	maxLOC := fs.Int("max-loc", 500, "maximum target lines per source file before flagging oversized")
	limit := fs.Int("limit", 50, "maximum items returned per audit section")
	prefix := fs.String("prefix", "", "optional repository-relative path prefix filter")
	format := fs.String("format", "markdown", "output format: markdown or json")
	jsonOutput := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("audit does not accept positional arguments")
	}
	if *maxLOC <= 0 {
		return errors.New("--max-loc must be positive")
	}
	if *limit <= 0 {
		return errors.New("--limit must be positive")
	}
	dataset, err := loadSelectedDataset(context.Background(), *dir, *database, *snapshotID, *repositoryID, flagWasSet(fs, "dir"))
	if err != nil {
		return err
	}
	report := audit.Analyze(dataset.Bundle, dataset.Graph, audit.Options{
		MaxLOC:     *maxLOC,
		Limit:      *limit,
		PathPrefix: *prefix,
	})
	if *jsonOutput || strings.EqualFold(*format, "json") {
		return writeJSONStdout(report)
	}
	if !strings.EqualFold(*format, "markdown") {
		return fmt.Errorf("unsupported audit format %q; use markdown or json", *format)
	}
	fmt.Print(audit.RenderMarkdown(report))
	return nil
}
