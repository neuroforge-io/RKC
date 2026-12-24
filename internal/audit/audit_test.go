package audit

import (
	"strings"
	"testing"

	"github.com/neuroforge-io/RKC/pkg/rkcmodel"
)

func TestAnalyzeDetectsOversizedDuplicatesFamiliesOrphansAndCycles(t *testing.T) {
	bundle := rkcmodel.Bundle{
		Snapshot: rkcmodel.Snapshot{ID: "rkc:snapshot:0123456789abcdef01234567"},
		Artifacts: []rkcmodel.Artifact{
			{ID: "a1", Path: "scripts/verify_v1.py", Language: "python", LineCount: 700, SizeBytes: 20000, SHA256: "aaaaaaaaaaaaaaaa", Text: true},
			{ID: "a2", Path: "scripts/verify_v2.py", Language: "python", LineCount: 700, SizeBytes: 20000, SHA256: "aaaaaaaaaaaaaaaa", Text: true},
			{ID: "a3", Path: "src/core.py", Language: "python", LineCount: 120, SizeBytes: 3000, SHA256: "bbbbbbbbbbbbbbbb", Text: true},
			{ID: "a4", Path: "src/helper.py", Language: "python", LineCount: 90, SizeBytes: 2000, SHA256: "cccccccccccccccc", Text: true},
		},
		Nodes: []rkcmodel.Node{
			{ID: "n1", Kind: "function", Name: "run_v1", ArtifactID: "a1", PublicSurface: true},
			{ID: "n2", Kind: "function", Name: "core_fn", ArtifactID: "a3", PublicSurface: true},
			{ID: "n3", Kind: "function", Name: "helper_fn", ArtifactID: "a4", PublicSurface: true},
		},
		Edges: []rkcmodel.Edge{
			{ID: "e1", From: "n2", To: "n3", Kind: "calls"},
			{ID: "e2", From: "n3", To: "n2", Kind: "calls"},
		},
	}

	rep := Analyze(bundle, nil, Options{MaxLOC: 500, Limit: 20})
	if rep.SchemaVersion != SchemaVersion {
		t.Fatalf("schema = %q", rep.SchemaVersion)
	}
	if rep.Summary.OversizedArtifactCount != 2 {
		t.Fatalf("oversized = %d, want 2", rep.Summary.OversizedArtifactCount)
	}
	if rep.Summary.DuplicateClusterCount != 1 || rep.Summary.DuplicateRecoverableLOC != 700 {
		t.Fatalf("duplicates = %+v", rep.DuplicateClusters)
	}
	if rep.Summary.VersionFamilyCount != 1 || rep.Summary.FamilyRecoverableLOC != 700 {
		t.Fatalf("families = %+v", rep.VersionFamilies)
	}
	if rep.Summary.OrphanArtifactCount != 2 {
		t.Fatalf("orphans = %+v, want 2 (verify_v1, verify_v2)", rep.OrphanArtifacts)
	}
	if rep.Summary.OrphanSymbolCount != 1 || rep.OrphanSymbols[0].Name != "run_v1" {
		t.Fatalf("orphan symbols = %+v", rep.OrphanSymbols)
	}
	if rep.Summary.CycleCount != 1 || rep.Cycles[0].Size != 2 {
		t.Fatalf("cycles = %+v", rep.Cycles)
	}
	md := RenderMarkdown(rep)
	if !strings.Contains(md, "scripts/verify") || !strings.Contains(md, "Oversized") {
		t.Fatalf("unexpected markdown:\n%s", md)
	}
}

func TestAnalyzeDetectsNearDuplicatesAndSymbolOverlaps(t *testing.T) {
	shinglesA := []any{"s01", "s02", "s03", "s04", "s05", "s06", "s07", "s08"}
	shinglesB := []any{"s01", "s02", "s03", "s04", "s05", "s06", "s07", "s09"} // Jaccard = 7/9 = 0.7778 >= 0.70
	shinglesC := []any{"z01", "z02", "z03", "z04", "z05", "z06"}

	bundle := rkcmodel.Bundle{
		Snapshot: rkcmodel.Snapshot{ID: "rkc:snapshot:neardup0123456789abcdef"},
		Artifacts: []rkcmodel.Artifact{
			{ID: "a1", Path: "src/solver_alpha.py", Language: "python", LineCount: 180, SizeBytes: 5000, SHA256: "1111111111111111", Text: true},
			{ID: "a2", Path: "src/solver_beta.py", Language: "python", LineCount: 160, SizeBytes: 4800, SHA256: "2222222222222222", Text: true},
			{ID: "a3", Path: "src/unrelated.py", Language: "python", LineCount: 100, SizeBytes: 2500, SHA256: "3333333333333333", Text: true},
		},
		Nodes: []rkcmodel.Node{
			{ID: "m1", Kind: "module", Name: "solver_alpha", ArtifactID: "a1", Attributes: map[string]any{"ast_shingles": shinglesA}},
			{ID: "m2", Kind: "module", Name: "solver_beta", ArtifactID: "a2", Attributes: map[string]any{"ast_shingles": shinglesB}},
			{ID: "m3", Kind: "module", Name: "unrelated", ArtifactID: "a3", Attributes: map[string]any{"ast_shingles": shinglesC}},
			{ID: "f1", Kind: "function", Name: "solve_equation", Signature: "def solve_equation(expr)", ArtifactID: "a1", PublicSurface: true, Source: &rkcmodel.SourceRange{Path: "src/solver_alpha.py", StartLine: 10, EndLine: 60}, Attributes: map[string]any{"ast_fingerprint": "fp_shared", "ast_shingles": shinglesA}},
			{ID: "f2", Kind: "function", Name: "solve_equation", Signature: "def solve_equation(expr)", ArtifactID: "a2", PublicSurface: true, Source: &rkcmodel.SourceRange{Path: "src/solver_beta.py", StartLine: 12, EndLine: 58}, Attributes: map[string]any{"ast_fingerprint": "fp_shared", "ast_shingles": shinglesB}},
		},
	}

	rep := Analyze(bundle, nil, Options{MaxLOC: 500, Limit: 20, PathPrefix: "src/"})
	if rep.Summary.NearDuplicateClusterCount < 1 {
		t.Fatalf("expected near-duplicate cluster, got %+v", rep.NearDuplicateClusters)
	}
	foundMod := false
	for _, c := range rep.NearDuplicateClusters {
		if c.Kind == "module" && c.Similarity >= NearDuplicateJaccardThreshold && len(c.Paths) == 2 {
			foundMod = true
			if c.RecoverableLOC != 160 {
				t.Fatalf("expected recoverable_loc=160, got %d", c.RecoverableLOC)
			}
			if len(c.SharedSymbols) != 1 || c.SharedSymbols[0] != "solve_equation" {
				t.Fatalf("expected shared symbol solve_equation, got %+v", c.SharedSymbols)
			}
		}
	}
	if !foundMod {
		t.Fatalf("module near-duplicate cluster not found: %+v", rep.NearDuplicateClusters)
	}
	if rep.Summary.SymbolOverlapClusterCount != 1 {
		t.Fatalf("expected 1 symbol overlap cluster, got %d (%+v)", rep.Summary.SymbolOverlapClusterCount, rep.SymbolOverlapClusters)
	}
	ov := rep.SymbolOverlapClusters[0]
	if ov.SymbolName != "solve_equation" || !ov.StructuralSimilar || ov.ModuleCount != 2 {
		t.Fatalf("unexpected symbol overlap: %+v", ov)
	}
}
