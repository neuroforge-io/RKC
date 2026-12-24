package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/neuroforge-io/RKC/internal/brief"
	"github.com/neuroforge-io/RKC/internal/server"
	"github.com/neuroforge-io/RKC/internal/sourcepath"
)

func runBrief(args []string) error {
	var opts brief.Options
	fs := flag.NewFlagSet("brief", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dir := fs.String("dir", ".rkc", "compiled atlas directory")
	db := fs.String("database", "", "SQLite store instead of --dir")
	snapshot := fs.String("snapshot", "", "SQLite snapshot ID")
	repo := fs.String("repository", "", "SQLite repository ID")
	fs.StringVar(&opts.Root, "root", ".", "exact source directory used to build the atlas")
	template := fs.String("template", "", "operator-authored Markdown template")
	fs.StringVar(&opts.Prefix, "prefix", "Brief", "base name for generated Markdown files")
	out := fs.String("out", "", "new output directory outside the atlas")
	check := fs.Bool("check", false, "validate and show file sizes without writing")
	fs.IntVar(&opts.MaxBytes, "max-bytes", 4000000, "hard byte cap per Markdown file")
	fs.IntVar(&opts.MaxSources, "max-sources", 100, "maximum entries per register file")
	fs.BoolVar(&opts.OmitPaths, "omit-paths", false, "hide repository paths in the register")
	opts.Sources = map[string]string{}
	fs.Func("source", "allow a named source as ID=relative/path (repeatable)", func(v string) error {
		id, path, ok := strings.Cut(v, "=")
		if !ok || id == "" || path == "" || opts.Sources[id] != "" {
			return errors.New("expected unique ID=path")
		}
		opts.Sources[id] = path
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *template == "" || len(opts.Sources) == 0 || fs.NArg() != 0 || (*out == "") != *check || opts.MaxBytes <= 0 || opts.MaxSources <= 0 {
		return errors.New("brief needs --template, at least one --source, positive limits and either --out or --check")
	}
	f, err := sourcepath.OpenRegular(filepath.Dir(*template), filepath.Base(*template))
	if err != nil {
		return err
	}
	defer f.Close()
	opts.Template, err = io.ReadAll(io.LimitReader(f, brief.MaxTemplate+1))
	if err != nil {
		return err
	}
	ds, err := loadSelectedDataset(context.Background(), *dir, *db, *snapshot, *repo, flagWasSet(fs, "dir"))
	if err != nil {
		return err
	}
	switch ds.Integrity {
	case server.IntegrityVerified, server.IntegrityVerifiedLegacyUnmarked, server.IntegrityVerifiedStore:
	default:
		return errors.New("brief requires a verified atlas")
	}
	files, err := brief.Build(ds.Bundle, opts)
	if err != nil {
		return err
	}
	if !*check {
		if *db == "" {
			parent, err := filepath.EvalSymlinks(filepath.Dir(*out))
			if err != nil {
				return err
			}
			dest, err := filepath.Abs(filepath.Join(parent, filepath.Base(*out)))
			if err != nil {
				return err
			}
			if rel, err := filepath.Rel(ds.Root, dest); err == nil && (rel == "." || filepath.IsLocal(rel)) {
				return errors.New("brief output must be outside the atlas")
			}
		}
		if err := publishBrief(*out, files); err != nil {
			return err
		}
	}
	for _, f := range files {
		fmt.Printf("%s  %d bytes\n", f.Name, len(f.Data))
	}
	return nil
}

// Only create a new, private directory. Never overwrite or recursively clean
// a caller-owned directory. All render/validation errors precede this step.
func publishBrief(path string, files []brief.File) error {
	if err := os.Mkdir(path, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, file := range files {
		f, err := root.OpenFile(file.Name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, err = f.Write(file.Data)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	return nil
}
