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
