package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/neuroforge-io/RKC/internal/security/secrets"
	"github.com/neuroforge-io/RKC/pkg/rkcmodel"
)

func TestValidationMetadataRedactionSummaryDoesNotExposeValues(t *testing.T) {
	bundle := rkcmodel.Bundle{
		Artifacts: []rkcmodel.Artifact{
			{ID: "private-id-one", Path: "private-path-one", SHA256: "[REDACTED]"},
			{ID: "private-id-two", Path: "private-path-two", SHA256: "prefix[REDACTED]suffix"},
			{SHA256: "unrelated-invalid-value"},
		},
		Nodes: []rkcmodel.Node{
			{ID: "private-node", Name: "private-name", Kind: "[REDACTED]"},
			{Kind: "unrelated-kind"},
		},
	}
	got := validationMetadataRedactionSummary(bundle)
	if got != "artifact_sha256=2,node_kind=1" {
		t.Fatalf("unexpected aggregate metadata summary: %q", got)
	}
	for _, value := range []string{"private", "prefix", "suffix", "unrelated", "[REDACTED]"} {
		if strings.Contains(got, value) {
			t.Fatal("metadata failure diagnostic exposed a value")
		}
	}
}

func TestSyntheticCredentialCollisionPreservesInventoryAndVocabulary(t *testing.T) {
	for name, scan := range map[string]func(context.Context, Options) (rkcmodel.Bundle, rkcmodel.Coverage, error){
		"staged": Scan, "sequential": scanSequential,
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			code := "package fixture\nfunc Alpha() int { return 1 }\n"
			sum := sha256.Sum256([]byte(code))
			digest := hex.EncodeToString(sum[:])
			fields := make(map[string]string)
			fields["api_key"] = digest
			fields["client_secret"] = "function"
			raw, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			mustWritePipelineFile(t, filepath.Join(root, "module.go"), code)
			mustWritePipelineFile(t, filepath.Join(root, "settings.json"), string(raw))
			bundle, _, err := scan(context.Background(), Options{
				Root: root, ToolVersion: "synthetic-metadata-collision",
				SkipGitInspection: true, DisablePythonAST: true,
				DisableTypeScript: true, DisableFrameworks: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			moduleFound, functionFound := false, false
			for _, artifact := range bundle.Artifacts {
				if artifact.Path == "module.go" {
					moduleFound = true
					if artifact.SHA256 != digest {
						t.Fatal("authenticated module digest changed")
					}
				}
			}
			for _, node := range bundle.Nodes {
				if node.Kind == "function" && node.Name == "Alpha" {
					functionFound = true
				}
			}
			if !moduleFound || !functionFound {
				t.Fatal("canonical module or function metadata missing")
			}
			report := rkcmodel.ValidateBundle(bundle, rkcmodel.ValidationOptions{StrictVocabulary: true, RequireEvidence: true})
			if report.HasErrors() {
				t.Fatal("synthetic collision failed unchanged strict validation")
			}
		})
	}
}

func TestDetachedInventoryArtifactsRejectsForgedDuplicateWithSpareBackingCapacity(t *testing.T) {
	original := rkcmodel.Artifact{
		ID: "source-artifact", Path: "module.go", Kind: "file",
		SizeBytes: 1, SHA256: strings.Repeat("a", 64), Status: "text",
	}
	// Reproduce the exact len=1/cap=2 custody counterexample. An unsafe shared
	// slice lets append plus in-place dedupe overwrite the trusted observation.
	observed := make([]rkcmodel.Artifact, 1, 2)
	observed[0] = original
	bundle := rkcmodel.Bundle{Artifacts: detachedInventoryArtifacts(observed)}
	forged := original
	forged.SHA256 = strings.Repeat("b", 64)
	forged.Status = "semantic_parsed"
	mergeFragment(&bundle, rkcmodel.Fragment{Artifacts: []rkcmodel.Artifact{forged}})
	dedupeBundle(&bundle)
	if !reflect.DeepEqual(observed[0], original) {
		t.Fatal("plugin append/dedupe rewrote the trusted inventory")
	}
	if len(bundle.Artifacts) != 1 || bundle.Artifacts[0].SHA256 != forged.SHA256 {
		t.Fatal("higher-rank duplicate was not exercised")
	}
	secrets.SanitizeBundleWithInventory(&bundle, []string{forged.SHA256}, observed)
	if bundle.Artifacts[0].SHA256 != "[REDACTED]" {
		t.Fatal("forged duplicate digest inherited inventory authority")
	}
}

func TestStagedPluginMergeAndResolveCannotRewriteInventoryAuthority(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		mustWritePipelineFile(t, filepath.Join(root, name), "bounded synthetic content\n")
	}
	state := &stagedScanState{
		root:           root,
		opts:           Options{Root: root, ToolVersion: "inventory-custody-regression", SkipGitInspection: true},
		artifactByPath: make(map[string]string),
		fragments:      make(map[string]rkcmodel.Fragment),
		parsed:         make(map[string]struct{}),
	}
	if _, err := state.runInventory(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(state.inventory.Artifacts) != 3 || len(state.bundle.Artifacts) != 3 {
		t.Fatal("complete synthetic inventory was not constructed")
	}
	if &state.inventory.Artifacts[0] == &state.bundle.Artifacts[0] {
		t.Fatal("staged constructor shared mutable inventory slice storage")
	}
	original := append([]rkcmodel.Artifact(nil), state.inventory.Artifacts...)
	forged := original[0]
	forged.SHA256 = strings.Repeat("b", 64)
	forged.Status = "semantic_parsed"
	state.fragments["go-syntax"] = rkcmodel.Fragment{Artifacts: []rkcmodel.Artifact{forged}}
	state.secretLiterals = []string{forged.SHA256}
	if _, err := state.runMerge(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := state.runResolve(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(state.inventory.Artifacts, original) {
		t.Fatal("staged plugin merge/resolve changed trusted inventory bindings")
	}
	found := false
	for _, artifact := range state.bundle.Artifacts {
		if artifact.ID == forged.ID {
			found = true
			if artifact.SHA256 != "[REDACTED]" {
				t.Fatal("staged forged digest retained trusted authority")
			}
		}
	}
	if !found {
		t.Fatal("forged duplicate was not exercised")
	}
}
