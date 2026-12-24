// Package audit provides deterministic repository hygiene, bloat, clone,
// orphan, and cycle analysis over one immutable compiled RKC bundle and graph.
package audit

import (
	"fmt"
	"path"
	"sort"
	"strings"

	graphindex "github.com/neuroforge-io/RKC/internal/graph"
	"github.com/neuroforge-io/RKC/pkg/rkcmodel"
)

// SchemaVersion identifies the deterministic JSON contract for rkc audit.
const SchemaVersion = "rkc-audit/v1"

// Options controls thresholds and output bounds for deterministic auditing.
type Options struct {
	MaxLOC     int
	Limit      int
	PathPrefix string
}

// Summary aggregates exact repository-wide audit counts prior to list bounds.
type Summary struct {
	TotalArtifacts              int `json:"total_artifacts"`
	TotalLines                  int `json:"total_lines"`
	OversizedArtifactCount      int `json:"oversized_artifact_count"`
	DuplicateClusterCount       int `json:"duplicate_cluster_count"`
	DuplicateRecoverableLOC     int `json:"duplicate_recoverable_loc"`
	NearDuplicateClusterCount   int `json:"near_duplicate_cluster_count"`
	NearDuplicateRecoverableLOC int `json:"near_duplicate_recoverable_loc"`
	SymbolOverlapClusterCount   int `json:"symbol_overlap_cluster_count"`
	VersionFamilyCount          int `json:"version_family_count"`
	FamilyRecoverableLOC        int `json:"family_recoverable_loc"`
	OrphanArtifactCount         int `json:"orphan_artifact_count"`
	OrphanSymbolCount           int `json:"orphan_symbol_count"`
	CycleCount                  int `json:"cycle_count"`
}

// OversizedArtifact reports a file whose line count exceeds Options.MaxLOC.
type OversizedArtifact struct {
	Path      string `json:"path"`
	Language  string `json:"language,omitempty"`
	LineCount int    `json:"line_count"`
	ExcessLOC int    `json:"excess_loc"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// DuplicateCluster reports two or more artifacts with identical SHA-256 digests.
type DuplicateCluster struct {
	SHA256           string   `json:"sha256"`
	Paths            []string `json:"paths"`
	LineCount        int      `json:"line_count"`
	RecoverableLOC   int      `json:"recoverable_loc"`
	RecoverableBytes int64    `json:"recoverable_bytes"`
}

// VersionFamily reports version-/wave-/stage-numbered files sharing a base stem.
type VersionFamily struct {
	FamilyKey      string   `json:"family_key"`
	Paths          []string `json:"paths"`
	MemberCount    int      `json:"member_count"`
	TotalLOC       int      `json:"total_loc"`
	RecoverableLOC int      `json:"recoverable_loc"`
}

// OrphanArtifact reports a parsed source file with zero incoming graph edges
// from outside the file itself.
type OrphanArtifact struct {
	Path      string `json:"path"`
	Language  string `json:"language,omitempty"`
	LineCount int    `json:"line_count"`
}

// OrphanSymbol reports a public symbol with zero incoming edges from external artifacts.
type OrphanSymbol struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	QualifiedName string `json:"qualified_name,omitempty"`
	Kind          string `json:"kind"`
	Path          string `json:"path,omitempty"`
}

// Cycle reports a strongly connected component containing two or more nodes.
type Cycle struct {
	ID      int      `json:"id"`
	NodeIDs []string `json:"node_ids"`
	Size    int      `json:"size"`
}

// Report is the deterministic repository audit output for one RKC snapshot.
type Report struct {
	SchemaVersion         string                 `json:"schema_version"`
	SnapshotID            string                 `json:"snapshot_id"`
	MaxLOC                int                    `json:"max_loc"`
	PathPrefix            string                 `json:"path_prefix,omitempty"`
	Summary               Summary                `json:"summary"`
	OversizedArtifacts    []OversizedArtifact    `json:"oversized_artifacts"`
	DuplicateClusters     []DuplicateCluster     `json:"duplicate_clusters"`
	NearDuplicateClusters []NearDuplicateCluster `json:"near_duplicate_clusters"`
	SymbolOverlapClusters []SymbolOverlapCluster `json:"symbol_overlap_clusters"`
	VersionFamilies       []VersionFamily        `json:"version_families"`
	OrphanArtifacts       []OrphanArtifact       `json:"orphan_artifacts"`
	OrphanSymbols         []OrphanSymbol         `json:"orphan_symbols"`
	Cycles                []Cycle                `json:"cycles"`
}

// Analyze inspects one compiled bundle and graph index deterministically.
func Analyze(bundle rkcmodel.Bundle, idx *graphindex.Index, opts Options) Report {
	if opts.MaxLOC <= 0 {
		opts.MaxLOC = 500
	}
	if opts.Limit <= 0 {
		opts.Limit = 50
	}
	prefix := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(opts.PathPrefix), "\\", "/"), "./")
	if idx == nil {
		idx = graphindex.Build(bundle.Nodes, bundle.Edges)
	}

	report := Report{
		SchemaVersion:         SchemaVersion,
		SnapshotID:            bundle.Snapshot.ID,
		MaxLOC:                opts.MaxLOC,
		PathPrefix:            prefix,
		OversizedArtifacts:    []OversizedArtifact{},
		DuplicateClusters:     []DuplicateCluster{},
		NearDuplicateClusters: []NearDuplicateCluster{},
		SymbolOverlapClusters: []SymbolOverlapCluster{},
		VersionFamilies:       []VersionFamily{},
		OrphanArtifacts:       []OrphanArtifact{},
		OrphanSymbols:         []OrphanSymbol{},
		Cycles:                []Cycle{},
	}

	artifactByID := make(map[string]rkcmodel.Artifact, len(bundle.Artifacts))
	bySHA := map[string][]rkcmodel.Artifact{}
	byFamily := map[string][]rkcmodel.Artifact{}
	filteredArtifacts := make([]rkcmodel.Artifact, 0, len(bundle.Artifacts))

	for _, art := range bundle.Artifacts {
		artifactByID[art.ID] = art
		if prefix != "" && !strings.HasPrefix(art.Path, prefix) {
			continue
		}
		filteredArtifacts = append(filteredArtifacts, art)
		report.Summary.TotalArtifacts++
		report.Summary.TotalLines += art.LineCount

		if art.Text && art.LineCount > opts.MaxLOC {
			report.OversizedArtifacts = append(report.OversizedArtifacts, OversizedArtifact{
				Path:      art.Path,
				Language:  art.Language,
				LineCount: art.LineCount,
				ExcessLOC: art.LineCount - opts.MaxLOC,
				SizeBytes: art.SizeBytes,
			})
		}
		if art.Text && art.SHA256 != "" && art.LineCount > 0 {
			bySHA[art.SHA256] = append(bySHA[art.SHA256], art)
		}
		if fam, ok := CanonicalFamilyStem(art.Path); ok {
			byFamily[fam] = append(byFamily[fam], art)
		}
	}

	sort.Slice(report.OversizedArtifacts, func(i, j int) bool {
		if report.OversizedArtifacts[i].LineCount != report.OversizedArtifacts[j].LineCount {
			return report.OversizedArtifacts[i].LineCount > report.OversizedArtifacts[j].LineCount
		}
		return report.OversizedArtifacts[i].Path < report.OversizedArtifacts[j].Path
	})
	report.Summary.OversizedArtifactCount = len(report.OversizedArtifacts)

	for sha, group := range bySHA {
		if len(group) < 2 {
			continue
		}
		paths := make([]string, len(group))
		for i, a := range group {
			paths[i] = a.Path
		}
		sort.Strings(paths)
		recLOC := group[0].LineCount * (len(group) - 1)
		recBytes := group[0].SizeBytes * int64(len(group)-1)
		report.DuplicateClusters = append(report.DuplicateClusters, DuplicateCluster{
			SHA256:           sha,
			Paths:            paths,
			LineCount:        group[0].LineCount,
			RecoverableLOC:   recLOC,
			RecoverableBytes: recBytes,
		})
		report.Summary.DuplicateRecoverableLOC += recLOC
	}
	sort.Slice(report.DuplicateClusters, func(i, j int) bool {
		if report.DuplicateClusters[i].RecoverableLOC != report.DuplicateClusters[j].RecoverableLOC {
			return report.DuplicateClusters[i].RecoverableLOC > report.DuplicateClusters[j].RecoverableLOC
		}
		return report.DuplicateClusters[i].SHA256 < report.DuplicateClusters[j].SHA256
	})
	report.Summary.DuplicateClusterCount = len(report.DuplicateClusters)

	for fam, group := range byFamily {
		if len(group) < 2 {
			continue
		}
		paths := make([]string, len(group))
		totalLOC := 0
		maxLOC := 0
		for i, a := range group {
			paths[i] = a.Path
			totalLOC += a.LineCount
			if a.LineCount > maxLOC {
				maxLOC = a.LineCount
			}
		}
		sort.Strings(paths)
		recLOC := totalLOC - maxLOC
		report.VersionFamilies = append(report.VersionFamilies, VersionFamily{
			FamilyKey:      fam,
			Paths:          paths,
			MemberCount:    len(group),
			TotalLOC:       totalLOC,
			RecoverableLOC: recLOC,
		})
		report.Summary.FamilyRecoverableLOC += recLOC
	}
	sort.Slice(report.VersionFamilies, func(i, j int) bool {
		if report.VersionFamilies[i].RecoverableLOC != report.VersionFamilies[j].RecoverableLOC {
			return report.VersionFamilies[i].RecoverableLOC > report.VersionFamilies[j].RecoverableLOC
		}
		return report.VersionFamilies[i].FamilyKey < report.VersionFamilies[j].FamilyKey
	})
	report.Summary.VersionFamilyCount = len(report.VersionFamilies)

	// External incoming-reference map for orphan artifact & symbol detection.
	externalArtifactRefs := map[string]int{}
	externalNodeRefs := map[string]int{}
	for _, edge := range bundle.Edges {
		if edge.Kind == "contains" || edge.Kind == "defines" {
			continue
		}
		fromNode, okFrom := idx.Nodes[edge.From]
		toNode, okTo := idx.Nodes[edge.To]
		if !okFrom || !okTo {
			continue
		}
		if fromNode.ArtifactID != "" && fromNode.ArtifactID == toNode.ArtifactID {
			continue
		}
		externalNodeRefs[toNode.ID]++
		if toNode.ArtifactID != "" {
			externalArtifactRefs[toNode.ArtifactID]++
		}
	}

	for _, art := range filteredArtifacts {
		if !art.Text || art.Language == "" || art.Language == "markdown" || art.Language == "json" || art.Language == "yaml" || art.Language == "toml" {
			continue
		}
		if externalArtifactRefs[art.ID] == 0 {
			report.OrphanArtifacts = append(report.OrphanArtifacts, OrphanArtifact{
				Path:      art.Path,
				Language:  art.Language,
				LineCount: art.LineCount,
			})
		}
	}
	sort.Slice(report.OrphanArtifacts, func(i, j int) bool {
		if report.OrphanArtifacts[i].LineCount != report.OrphanArtifacts[j].LineCount {
			return report.OrphanArtifacts[i].LineCount > report.OrphanArtifacts[j].LineCount
		}
		return report.OrphanArtifacts[i].Path < report.OrphanArtifacts[j].Path
	})
	report.Summary.OrphanArtifactCount = len(report.OrphanArtifacts)

	for _, node := range bundle.Nodes {
		if !node.PublicSurface {
			continue
		}
		if node.Kind == "repository" || node.Kind == "directory" || node.Kind == "file" || node.Kind == "module" {
			continue
		}
		artPath := ""
		if art, ok := artifactByID[node.ArtifactID]; ok {
			artPath = art.Path
		} else if node.Source != nil {
			artPath = node.Source.Path
		}
		if prefix != "" && !strings.HasPrefix(artPath, prefix) {
			continue
		}
		if externalNodeRefs[node.ID] == 0 {
			report.OrphanSymbols = append(report.OrphanSymbols, OrphanSymbol{
				ID:            node.ID,
				Name:          node.Name,
				QualifiedName: node.QualifiedName,
				Kind:          node.Kind,
				Path:          artPath,
			})
		}
	}
	sort.Slice(report.OrphanSymbols, func(i, j int) bool {
		if report.OrphanSymbols[i].Path != report.OrphanSymbols[j].Path {
			return report.OrphanSymbols[i].Path < report.OrphanSymbols[j].Path
		}
		return report.OrphanSymbols[i].ID < report.OrphanSymbols[j].ID
	})
	report.Summary.OrphanSymbolCount = len(report.OrphanSymbols)

	for _, comp := range idx.StronglyConnectedComponents(nil) {
		if !comp.Cyclic || len(comp.NodeIDs) < 2 {
			continue
		}
		report.Cycles = append(report.Cycles, Cycle{
			ID:      comp.ID,
			NodeIDs: append([]string(nil), comp.NodeIDs...),
			Size:    len(comp.NodeIDs),
		})
	}
	sort.Slice(report.Cycles, func(i, j int) bool {
		if report.Cycles[i].Size != report.Cycles[j].Size {
			return report.Cycles[i].Size > report.Cycles[j].Size
		}
		return report.Cycles[i].ID < report.Cycles[j].ID
	})
	report.Summary.CycleCount = len(report.Cycles)

	report.NearDuplicateClusters, report.Summary.NearDuplicateRecoverableLOC = analyzeNearDuplicates(
		filteredArtifacts, bundle, artifactByID, prefix,
	)
	report.Summary.NearDuplicateClusterCount = len(report.NearDuplicateClusters)

	report.SymbolOverlapClusters = analyzeSymbolOverlaps(bundle, artifactByID, prefix)
	report.Summary.SymbolOverlapClusterCount = len(report.SymbolOverlapClusters)

	// Apply deterministic list limits after exact summary counts are recorded.
	if len(report.OversizedArtifacts) > opts.Limit {
		report.OversizedArtifacts = report.OversizedArtifacts[:opts.Limit]
	}
	if len(report.DuplicateClusters) > opts.Limit {
		report.DuplicateClusters = report.DuplicateClusters[:opts.Limit]
	}
	if len(report.NearDuplicateClusters) > opts.Limit {
		report.NearDuplicateClusters = report.NearDuplicateClusters[:opts.Limit]
	}
	if len(report.SymbolOverlapClusters) > opts.Limit {
		report.SymbolOverlapClusters = report.SymbolOverlapClusters[:opts.Limit]
	}
	if len(report.VersionFamilies) > opts.Limit {
		report.VersionFamilies = report.VersionFamilies[:opts.Limit]
	}
	if len(report.OrphanArtifacts) > opts.Limit {
		report.OrphanArtifacts = report.OrphanArtifacts[:opts.Limit]
	}
	if len(report.OrphanSymbols) > opts.Limit {
		report.OrphanSymbols = report.OrphanSymbols[:opts.Limit]
	}
	if len(report.Cycles) > opts.Limit {
		report.Cycles = report.Cycles[:opts.Limit]
	}
	return report
}

// CanonicalFamilyStem strips numeric version/wave/sprint/stage/pass/date tokens
// from an artifact filename to group sprawl variants under one canonical root.
func CanonicalFamilyStem(filePath string) (string, bool) {
	dir := path.Dir(filePath)
	base := path.Base(filePath)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	parts := strings.Split(stem, "_")
	cleaned := make([]string, 0, len(parts))
	changed := false
	for _, tok := range parts {
		low := strings.ToLower(tok)
		if isVersionSprawlToken(low) {
			changed = true
			continue
		}
		cleaned = append(cleaned, tok)
	}
	if !changed || len(cleaned) == 0 {
		return "", false
	}
	joined := strings.Join(cleaned, "_")
	if dir == "." || dir == "" {
		return joined, true
	}
	return dir + "/" + joined, true
}

func isVersionSprawlToken(low string) bool {
	if len(low) >= 2 && (low[0] == 'v' || low[0] == 'r' || low[0] == 'e' || low[0] == 'p') && allDigits(low[1:]) {
		return true
	}
	for _, pfx := range []string{"wave", "sprint", "stage", "pass"} {
		if strings.HasPrefix(low, pfx) && len(low) > len(pfx) && low[len(pfx)] >= '0' && low[len(pfx)] <= '9' {
			return true
		}
	}
	return len(low) == 8 && strings.HasPrefix(low, "202") && allDigits(low)
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// RenderMarkdown formats an audit report as concise, high-signal Markdown.
func RenderMarkdown(r Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# RKC Repository Hygiene Audit (`%s`)\n\n", r.SnapshotID)
	fmt.Fprintf(&b, "- Artifacts scanned: **%d** (%d total LOC)\n", r.Summary.TotalArtifacts, r.Summary.TotalLines)
	fmt.Fprintf(&b, "- Oversized (>%d LOC): **%d**\n", r.MaxLOC, r.Summary.OversizedArtifactCount)
	fmt.Fprintf(&b, "- Exact duplicate clusters: **%d** (~%d recoverable LOC)\n", r.Summary.DuplicateClusterCount, r.Summary.DuplicateRecoverableLOC)
	fmt.Fprintf(&b, "- Near-duplicate clusters (>=0.70 Jaccard): **%d** (~%d recoverable LOC)\n", r.Summary.NearDuplicateClusterCount, r.Summary.NearDuplicateRecoverableLOC)
	fmt.Fprintf(&b, "- Public symbol overlap clusters: **%d**\n", r.Summary.SymbolOverlapClusterCount)
	fmt.Fprintf(&b, "- Version/wave sprawl families: **%d** (~%d recoverable LOC)\n", r.Summary.VersionFamilyCount, r.Summary.FamilyRecoverableLOC)
	fmt.Fprintf(&b, "- Unreferenced orphan artifacts: **%d** | Orphan public symbols: **%d**\n", r.Summary.OrphanArtifactCount, r.Summary.OrphanSymbolCount)
	fmt.Fprintf(&b, "- Dependency cycles (SCC >= 2): **%d**\n", r.Summary.CycleCount)

	if len(r.VersionFamilies) > 0 {
		b.WriteString("\n## Top Version/Wave Consolidation Families\n\n")
		for _, fam := range r.VersionFamilies {
			fmt.Fprintf(&b, "- `%s`: %d files, %d LOC (~%d recoverable LOC)\n", fam.FamilyKey, fam.MemberCount, fam.TotalLOC, fam.RecoverableLOC)
		}
	}
	if len(r.DuplicateClusters) > 0 {
		b.WriteString("\n## Exact Duplicate Clusters\n\n")
		for _, dup := range r.DuplicateClusters {
			fmt.Fprintf(&b, "- `%s`: %d files x %d LOC (~%d recoverable LOC)\n", dup.SHA256[:min(12, len(dup.SHA256))], len(dup.Paths), dup.LineCount, dup.RecoverableLOC)
		}
	}
	if len(r.OversizedArtifacts) > 0 {
		b.WriteString("\n## Top Oversized Modules\n\n")
		for _, ov := range r.OversizedArtifacts {
			fmt.Fprintf(&b, "- `%s`: %d LOC (+%d over cap)\n", ov.Path, ov.LineCount, ov.ExcessLOC)
		}
	}
	return b.String()
}
