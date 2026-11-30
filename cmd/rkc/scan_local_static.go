package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/neuroforge-io/RKC/internal/resourceguard"
)

const (
	staticMaxWorkers         = 2
	staticMaxMemoryMiB       = 512
	staticMaxFiles           = 30000
	staticMaxRepositoryBytes = 512 << 20
	staticMaxFileBytes       = 8 << 20
	staticMaxTextBytes       = 2 << 20
)

func runLocalStaticScan(ctx context.Context, args []string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	return runScanProfile(ctx, args, nil, true)
}

func prepareLocalStaticScan() (func(), error) {
	if err := resourceguard.CurrentPriorityCheck()(); err != nil {
		return nil, fmt.Errorf("local static scan priority check: %w", err)
	}
	if err := resourceguard.CheckHostAvailableMemory(); err != nil {
		return nil, fmt.Errorf("local static scan host-memory check: %w", err)
	}
	oldThreads := runtime.GOMAXPROCS(0)
	runtime.GOMAXPROCS(min(oldThreads, staticMaxWorkers))
	oldLimit := debug.SetMemoryLimit(-1)
	debug.SetMemoryLimit(min(oldLimit, int64(staticMaxMemoryMiB)<<20))
	return func() {
		debug.SetMemoryLimit(oldLimit)
		runtime.GOMAXPROCS(oldThreads)
	}, nil
}

// A static scan never falls back to launching helpers. The top-level CLI is
// the only entry point that selects it; guided and background work keep their
// existing kernel-resource requirements.
func validateLocalStaticOptions(fs *flag.FlagSet, noPython, noGit bool, workers int,
	memory int64, files int, repository, file, text int64) error {
	if !noPython || !noGit {
		return errors.New("--local-static cannot enable Python or Git metadata helpers")
	}
	var forbidden error
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "config", "python", "python-plugin", "git", "ref", "clone-depth",
			"submodules", "git-timeout", "acquire-temp", "keep-materialized", "allow-file-url",
			"scip-generate", "scip-tool", "scip-lock", "scip-no-pin-check", "scip-index", "history", "trace",
			"no-secret-scan", "unsafe-include-secret-values":
			forbidden = errors.Join(forbidden, fmt.Errorf("--local-static does not accept --%s", f.Name))
		}
	})
	if forbidden != nil {
		return forbidden
	}
	if workers > staticMaxWorkers || memory > staticMaxMemoryMiB ||
		files < 1 || files > staticMaxFiles || repository < 1 || repository > staticMaxRepositoryBytes ||
		file < 1 || file > staticMaxFileBytes || text < 1 || text > staticMaxTextBytes {
		return fmt.Errorf("--local-static requires positive inventory limits and caps of %d workers, %d MiB scheduler budget, %d paths, %d repository bytes, %d file bytes, %d text bytes",
			staticMaxWorkers, staticMaxMemoryMiB, staticMaxFiles, staticMaxRepositoryBytes, staticMaxFileBytes, staticMaxTextBytes)
	}
	return nil
}
