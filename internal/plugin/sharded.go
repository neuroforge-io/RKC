package plugin

import (
	"context"
	"runtime"
	"sort"
	"sync"

	"github.com/neuroforge-io/RKC/internal/model"
)

const (
	// DefaultPythonShardSize bounds each isolated worker batch so neither the
	// 60s wall-time ceiling nor the 64 MiB stdout ceiling is exceeded on large
	// Python repositories.
	DefaultPythonShardSize = 200
	// MaxPythonShardWorkers caps concurrent isolated worker processes.
	MaxPythonShardWorkers = 8
)

// RunPythonSharded partitions a Python AST extraction request into deterministic
// path-sorted chunks of at most shardSize files and executes them across a
// bounded worker pool respecting GOMAXPROCS, merging all fragments in canonical
// deterministic ID order.
func RunPythonSharded(ctx context.Context, request Request, opts PythonOptions, shardSize int) (model.Fragment, error) {
	if len(request.Files) == 0 {
		return model.Fragment{}, nil
	}
	if shardSize <= 0 {
		shardSize = DefaultPythonShardSize
	}
	ordered := append([]FileRef(nil), request.Files...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].Path != ordered[j].Path {
			return ordered[i].Path < ordered[j].Path
		}
		return ordered[i].ID < ordered[j].ID
	})
	if len(ordered) <= shardSize {
		req := request
		req.Files = ordered
		return RunPython(ctx, req, opts)
	}

	shards := make([][]FileRef, 0, (len(ordered)+shardSize-1)/shardSize)
	for start := 0; start < len(ordered); start += shardSize {
		end := start + shardSize
		if end > len(ordered) {
			end = len(ordered)
		}
		shards = append(shards, ordered[start:end])
	}

	workers := runtime.GOMAXPROCS(0)
	if cpu := runtime.NumCPU(); cpu < workers {
		workers = cpu
	}
	if workers > MaxPythonShardWorkers {
		workers = MaxPythonShardWorkers
	}
	if workers > len(shards) {
		workers = len(shards)
	}
	if workers < 1 {
		workers = 1
	}

	shardCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan int, len(shards))
	for i := range shards {
		jobs <- i
	}
	close(jobs)

	var (
		wg        sync.WaitGroup
		errMu     sync.Mutex
		firstErr  error
		fragments = make([]model.Fragment, len(shards))
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if shardCtx.Err() != nil {
					return
				}
				req := request
				req.Files = shards[idx]
				frag, err := RunPython(shardCtx, req, opts)
				if err != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel()
					}
					errMu.Unlock()
					return
				}
				// Assign by sorted shard index so duplicates never depend on worker timing.
				fragments[idx] = frag
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return model.Fragment{}, firstErr
	}
	if err := ctx.Err(); err != nil {
		return model.Fragment{}, err
	}
	return mergePythonFragmentsDeterministic(fragments), nil
}

func mergePythonFragmentsDeterministic(fragments []model.Fragment) model.Fragment {
	var (
		totalNodes, totalEdges, totalEvidence, totalDiags int
	)
	for _, f := range fragments {
		totalNodes += len(f.Nodes)
		totalEdges += len(f.Edges)
		totalEvidence += len(f.Evidence)
		totalDiags += len(f.Diagnostics)
	}
	merged := model.Fragment{
		Nodes:       make([]model.Node, 0, totalNodes),
		Edges:       make([]model.Edge, 0, totalEdges),
		Evidence:    make([]model.Evidence, 0, totalEvidence),
		Diagnostics: make([]model.Diagnostic, 0, totalDiags),
	}
	seenNodes := make(map[string]struct{}, totalNodes)
	seenEdges := make(map[string]struct{}, totalEdges)
	seenEvidence := make(map[string]struct{}, totalEvidence)
	seenDiags := make(map[string]struct{}, totalDiags)

	for _, f := range fragments {
		for _, n := range f.Nodes {
			if _, ok := seenNodes[n.ID]; ok {
				continue
			}
			seenNodes[n.ID] = struct{}{}
			merged.Nodes = append(merged.Nodes, n)
		}
		for _, e := range f.Edges {
			if _, ok := seenEdges[e.ID]; ok {
				continue
			}
			seenEdges[e.ID] = struct{}{}
			merged.Edges = append(merged.Edges, e)
		}
		for _, ev := range f.Evidence {
			if _, ok := seenEvidence[ev.ID]; ok {
				continue
			}
			seenEvidence[ev.ID] = struct{}{}
			merged.Evidence = append(merged.Evidence, ev)
		}
		for _, d := range f.Diagnostics {
			if _, ok := seenDiags[d.ID]; ok {
				continue
			}
			seenDiags[d.ID] = struct{}{}
			merged.Diagnostics = append(merged.Diagnostics, d)
		}
	}
	sort.Slice(merged.Nodes, func(i, j int) bool { return merged.Nodes[i].ID < merged.Nodes[j].ID })
	sort.Slice(merged.Edges, func(i, j int) bool { return merged.Edges[i].ID < merged.Edges[j].ID })
	sort.Slice(merged.Evidence, func(i, j int) bool { return merged.Evidence[i].ID < merged.Evidence[j].ID })
	sort.Slice(merged.Diagnostics, func(i, j int) bool { return merged.Diagnostics[i].ID < merged.Diagnostics[j].ID })
	return merged
}
