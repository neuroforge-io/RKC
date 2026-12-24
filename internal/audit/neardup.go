package audit

import (
	"math"
	"sort"
	"strings"

	"github.com/neuroforge-io/RKC/pkg/rkcmodel"
)

const (
	// NearDuplicateJaccardThreshold is the minimum Jaccard similarity over
	// normalized AST shingle sketches to flag a near-duplicate cluster.
	NearDuplicateJaccardThreshold = 0.70
	minShingleCountForCluster     = 4
	maxBucketSizeForPosting       = 64
)

// NearDuplicateCluster reports non-identical artifacts or functions whose
// normalized AST/token shingle Jaccard similarity is >= 0.70.
type NearDuplicateCluster struct {
	ClusterID      string   `json:"cluster_id"`
	Kind           string   `json:"kind"`
	Similarity     float64  `json:"similarity"`
	Paths          []string `json:"paths"`
	SharedSymbols  []string `json:"shared_symbols"`
	RecoverableLOC int      `json:"recoverable_loc"`
}

// SymbolOverlapCluster reports duplicate or near-duplicate public function or
// class definitions appearing across two or more distinct modules.
type SymbolOverlapCluster struct {
	SymbolName          string   `json:"symbol_name"`
	Kind                string   `json:"kind"`
	ModuleCount         int      `json:"module_count"`
	Paths               []string `json:"paths"`
	Signature           string   `json:"signature,omitempty"`
	StructuralSimilar   bool     `json:"structural_similar"`
	ConsolidationScore  int      `json:"consolidation_score"`
	EstimatedRecoverLOC int      `json:"estimated_recoverable_loc"`
}

type shingleRecord struct {
	key        string
	kind       string
	path       string
	sha256     string
	symbolName string
	loc        int
	shingles   map[string]struct{}
	shingleLst []string
	symbols    []string
}

func extractShingleList(attrs map[string]any) []string {
	if len(attrs) == 0 {
		return nil
	}
	raw, ok := attrs["ast_shingles"]
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []string:
		if len(v) == 0 {
			return nil
		}
		out := append([]string(nil), v...)
		sort.Strings(out)
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		if len(out) == 0 {
			return nil
		}
		sort.Strings(out)
		return out
	default:
		return nil
	}
}

func nodeLOC(n rkcmodel.Node) int {
	if n.Source != nil && n.Source.EndLine >= n.Source.StartLine && n.Source.StartLine > 0 {
		return n.Source.EndLine - n.Source.StartLine + 1
	}
	return 0
}

func jaccardSimilarity(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	small, large := a, b
	if len(small) > len(large) {
		small, large = large, small
	}
	inter := 0
	for k := range small {
		if _, ok := large[k]; ok {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return math.Round(float64(inter)/float64(union)*10000) / 10000
}

func analyzeNearDuplicates(
	filteredArtifacts []rkcmodel.Artifact,
	bundle rkcmodel.Bundle,
	artifactByID map[string]rkcmodel.Artifact,
	prefix string,
) ([]NearDuplicateCluster, int) {
	allowedArtifacts := make(map[string]rkcmodel.Artifact, len(filteredArtifacts))
	for _, a := range filteredArtifacts {
		allowedArtifacts[a.ID] = a
	}

	// Collect public symbols per artifact for shared_symbols reporting.
	artifactSymbols := make(map[string]map[string]struct{}, len(filteredArtifacts))
	records := make([]shingleRecord, 0, len(filteredArtifacts))

	for _, node := range bundle.Nodes {
		art, ok := allowedArtifacts[node.ArtifactID]
		if !ok {
			continue
		}
		if prefix != "" && !strings.HasPrefix(art.Path, prefix) {
			continue
		}
		if node.PublicSurface && (node.Kind == "function" || node.Kind == "class" || node.Kind == "method") {
			if artifactSymbols[art.ID] == nil {
				artifactSymbols[art.ID] = map[string]struct{}{}
			}
			artifactSymbols[art.ID][node.Name] = struct{}{}
		}
		if node.Kind != "module" && node.Kind != "function" {
			continue
		}
		shingles := extractShingleList(node.Attributes)
		if len(shingles) < minShingleCountForCluster {
			continue
		}
		set := make(map[string]struct{}, len(shingles))
		for _, s := range shingles {
			set[s] = struct{}{}
		}
		loc := art.LineCount
		sym := ""
		if node.Kind == "function" {
			loc = nodeLOC(node)
			if loc < 15 {
				continue
			}
			sym = node.Name
		}
		records = append(records, shingleRecord{
			key:        node.ID,
			kind:       node.Kind,
			path:       art.Path,
			sha256:     art.SHA256,
			symbolName: sym,
			loc:        loc,
			shingles:   set,
			shingleLst: shingles,
		})
	}
	if len(records) < 2 {
		return []NearDuplicateCluster{}, 0
	}

	sort.Slice(records, func(i, j int) bool {
		if records[i].kind != records[j].kind {
			return records[i].kind < records[j].kind
		}
		if records[i].path != records[j].path {
			return records[i].path < records[j].path
		}
		return records[i].key < records[j].key
	})

	// Build inverted posting index over shingle hashes for O(N) candidate generation.
	postings := make(map[string][]int, len(records)*4)
	for idx, rec := range records {
		for _, sh := range rec.shingleLst {
			bucketKey := rec.kind + ":" + sh
			postings[bucketKey] = append(postings[bucketKey], idx)
		}
	}

	// Disjoint-set union of near-duplicate pairs (excluding exact identical files).
	parent := make([]int, len(records))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra == rb {
			return
		}
		if ra < rb {
			parent[rb] = ra
		} else {
			parent[ra] = rb
		}
	}

	pairSim := map[[2]int]float64{}
	seenPairs := map[[2]int]struct{}{}
	for _, bucket := range postings {
		if len(bucket) < 2 || len(bucket) > maxBucketSizeForPosting {
			continue
		}
		for i := 0; i < len(bucket); i++ {
			a := bucket[i]
			for j := i + 1; j < len(bucket); j++ {
				b := bucket[j]
				if a > b {
					a, b = b, a
				}
				pair := [2]int{a, b}
				if _, checked := seenPairs[pair]; checked {
					continue
				}
				seenPairs[pair] = struct{}{}
				ra, rb := records[a], records[b]
				if ra.path == rb.path {
					continue
				}
				// Exact identical files are already reported in DuplicateClusters.
				if ra.kind == "module" && ra.sha256 != "" && ra.sha256 == rb.sha256 {
					continue
				}
				sim := jaccardSimilarity(ra.shingles, rb.shingles)
				if sim >= NearDuplicateJaccardThreshold {
					pairSim[pair] = sim
					union(a, b)
				}
			}
		}
	}

	groups := map[int][]int{}
	for idx := range records {
		root := find(idx)
		groups[root] = append(groups[root], idx)
	}

	clusters := make([]NearDuplicateCluster, 0)
	totalRecLOC := 0
	for _, members := range groups {
		if len(members) < 2 {
			continue
		}
		pathSet := map[string]struct{}{}
		symCount := map[string]int{}
		totalLOC := 0
		maxLOC := 0
		kind := records[members[0]].kind
		for _, m := range members {
			rec := records[m]
			pathSet[rec.path] = struct{}{}
			totalLOC += rec.loc
			if rec.loc > maxLOC {
				maxLOC = rec.loc
			}
			if rec.symbolName != "" {
				symCount[rec.symbolName]++
			}
		}
		if len(pathSet) < 2 {
			continue
		}
		paths := make([]string, 0, len(pathSet))
		for p := range pathSet {
			paths = append(paths, p)
		}
		sort.Strings(paths)

		// Compute average similarity across linked edges in this cluster.
		simSum := 0.0
		simCnt := 0
		for i := 0; i < len(members); i++ {
			for j := i + 1; j < len(members); j++ {
				a, b := members[i], members[j]
				if a > b {
					a, b = b, a
				}
				if s, ok := pairSim[[2]int{a, b}]; ok {
					simSum += s
					simCnt++
				}
			}
		}
		avgSim := NearDuplicateJaccardThreshold
		if simCnt > 0 {
			avgSim = math.Round((simSum/float64(simCnt))*10000) / 10000
		}

		// Collect shared public symbols across member artifacts.
		if kind == "module" {
			artPathToID := map[string]string{}
			for id, art := range artifactByID {
				if _, ok := pathSet[art.Path]; ok {
					artPathToID[art.Path] = id
				}
			}
			for _, p := range paths {
				for sym := range artifactSymbols[artPathToID[p]] {
					symCount[sym]++
				}
			}
		}
		shared := make([]string, 0)
		for sym, cnt := range symCount {
			if cnt >= 2 {
				shared = append(shared, sym)
			}
		}
		sort.Strings(shared)
		if len(shared) > 12 {
			shared = shared[:12]
		}

		recLOC := totalLOC - maxLOC
		totalRecLOC += recLOC
		clusters = append(clusters, NearDuplicateCluster{
			ClusterID:      rkcmodel.StableID("neardup", kind, strings.Join(paths, "|")),
			Kind:           kind,
			Similarity:     avgSim,
			Paths:          paths,
			SharedSymbols:  shared,
			RecoverableLOC: recLOC,
		})
	}

	sort.Slice(clusters, func(i, j int) bool {
		if clusters[i].RecoverableLOC != clusters[j].RecoverableLOC {
			return clusters[i].RecoverableLOC > clusters[j].RecoverableLOC
		}
		if clusters[i].Similarity != clusters[j].Similarity {
			return clusters[i].Similarity > clusters[j].Similarity
		}
		return clusters[i].ClusterID < clusters[j].ClusterID
	})
	return clusters, totalRecLOC
}

func analyzeSymbolOverlaps(
	bundle rkcmodel.Bundle,
	artifactByID map[string]rkcmodel.Artifact,
	prefix string,
) []SymbolOverlapCluster {
	type symEntry struct {
		path      string
		signature string
		loc       int
		fp        string
	}
	grouped := map[string][]symEntry{}
	for _, node := range bundle.Nodes {
		if !node.PublicSurface || (node.Kind != "function" && node.Kind != "class") {
			continue
		}
		if node.Name == "" || node.Name == "main" || strings.HasPrefix(node.Name, "test_") {
			continue
		}
		artPath := ""
		if art, ok := artifactByID[node.ArtifactID]; ok {
			artPath = art.Path
		} else if node.Source != nil {
			artPath = node.Source.Path
		}
		if artPath == "" || (prefix != "" && !strings.HasPrefix(artPath, prefix)) {
			continue
		}
		fp := ""
		if raw, ok := node.Attributes["ast_fingerprint"].(string); ok {
			fp = raw
		}
		key := node.Kind + ":" + node.Name
		grouped[key] = append(grouped[key], symEntry{
			path:      artPath,
			signature: node.Signature,
			loc:       nodeLOC(node),
			fp:        fp,
		})
	}

	overlaps := make([]SymbolOverlapCluster, 0)
	for key, entries := range grouped {
		kind, name, _ := strings.Cut(key, ":")
		byPath := map[string]symEntry{}
		for _, e := range entries {
			if prev, exists := byPath[e.path]; !exists || e.loc > prev.loc {
				byPath[e.path] = e
			}
		}
		if len(byPath) < 2 {
			continue
		}
		paths := make([]string, 0, len(byPath))
		fpCounts := map[string]int{}
		totalLOC := 0
		maxLOC := 0
		sig := ""
		for p, e := range byPath {
			paths = append(paths, p)
			totalLOC += e.loc
			if e.loc > maxLOC {
				maxLOC = e.loc
			}
			if e.fp != "" {
				fpCounts[e.fp]++
			}
			if sig == "" && e.signature != "" {
				sig = e.signature
			}
		}
		sort.Strings(paths)
		structuralSimilar := false
		for _, cnt := range fpCounts {
			if cnt >= 2 {
				structuralSimilar = true
				break
			}
		}
		recLOC := totalLOC - maxLOC
		score := len(paths) * 10
		if structuralSimilar {
			score += 25
		}
		score += recLOC / 5
		overlaps = append(overlaps, SymbolOverlapCluster{
			SymbolName:          name,
			Kind:                kind,
			ModuleCount:         len(paths),
			Paths:               paths,
			Signature:           sig,
			StructuralSimilar:   structuralSimilar,
			ConsolidationScore:  score,
			EstimatedRecoverLOC: recLOC,
		})
	}

	sort.Slice(overlaps, func(i, j int) bool {
		if overlaps[i].ConsolidationScore != overlaps[j].ConsolidationScore {
			return overlaps[i].ConsolidationScore > overlaps[j].ConsolidationScore
		}
		if overlaps[i].ModuleCount != overlaps[j].ModuleCount {
			return overlaps[i].ModuleCount > overlaps[j].ModuleCount
		}
		return overlaps[i].SymbolName < overlaps[j].SymbolName
	})
	return overlaps
}
