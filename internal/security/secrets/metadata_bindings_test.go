package secrets

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"

	"github.com/neuroforge-io/RKC/pkg/rkcmodel"
)

func metadataBindingFixture() (rkcmodel.Bundle, rkcmodel.Artifact, string) {
	code := []byte("package fixture\nfunc Alpha() int { return 1 }\n")
	sum := sha256.Sum256(code)
	digest := hex.EncodeToString(sum[:])
	observed := rkcmodel.Artifact{
		ID: "artifact", Path: "module.go", Kind: "file",
		SizeBytes: int64(len(code)), SHA256: digest, Status: "text",
	}
	parsed := observed
	parsed.Status = "syntax_parsed"
	attributes := map[string]any{"ordinary": "function " + digest}
	attributes["api_key"] = digest
	attributes["client_secret"] = "function"
	bundle := rkcmodel.Bundle{
		Artifacts: []rkcmodel.Artifact{parsed},
		Nodes: []rkcmodel.Node{{
			ID: "node", Kind: "function", Name: "Alpha", ArtifactID: "artifact",
			Attributes: attributes,
		}},
		Documents: []rkcmodel.Document{{
			Sections: []rkcmodel.DocumentSection{{
				PlainText: "function " + digest, Markdown: "function " + digest,
			}},
		}},
	}
	return bundle, observed, digest
}

func TestInventoryBoundSanitizationPreservesMetadataNotEqualCredentialValues(t *testing.T) {
	bundle, observed, digest := metadataBindingFixture()
	count := SanitizeBundleWithInventory(&bundle, []string{digest, "function"}, []rkcmodel.Artifact{observed})
	if count == 0 || bundle.Artifacts[0].SHA256 != digest || bundle.Nodes[0].Kind != "function" {
		t.Fatal("inventory digest or canonical enum changed")
	}
	for _, name := range []string{"api_key", "client_secret"} {
		if bundle.Nodes[0].Attributes[name] != redactionToken {
			t.Fatal("equal credential value escaped redaction")
		}
	}
	if value := bundle.Nodes[0].Attributes["ordinary"].(string); strings.Contains(value, digest) || strings.Contains(value, "function") {
		t.Fatal("ordinary content was incorrectly protected")
	}
	section := bundle.Documents[0].Sections[0]
	if strings.Contains(section.PlainText, digest) || strings.Contains(section.PlainText, "function") ||
		strings.Contains(section.Markdown, digest) || strings.Contains(section.Markdown, "function") {
		t.Fatal("document content was incorrectly protected")
	}
}

func TestUnboundOrAmbiguousInventoryDoesNotProtectDigest(t *testing.T) {
	cases := []struct {
		name           string
		change         func(*rkcmodel.Bundle, *rkcmodel.Artifact)
		inventoryCount int
	}{
		{"unbound", nil, 0},
		{"wrong_id", func(_ *rkcmodel.Bundle, a *rkcmodel.Artifact) { a.ID = "other" }, 1},
		{"wrong_path", func(_ *rkcmodel.Bundle, a *rkcmodel.Artifact) { a.Path = "other.go" }, 1},
		{"wrong_kind", func(_ *rkcmodel.Bundle, a *rkcmodel.Artifact) { a.Kind = "symlink" }, 1},
		{"wrong_size", func(_ *rkcmodel.Bundle, a *rkcmodel.Artifact) { a.SizeBytes++ }, 1},
		{"wrong_digest", func(_ *rkcmodel.Bundle, a *rkcmodel.Artifact) { a.SHA256 = strings.Repeat("b", 64) }, 1},
		{"duplicate_inventory", nil, 2},
		{"duplicate_bundle", func(b *rkcmodel.Bundle, _ *rkcmodel.Artifact) {
			b.Artifacts = append(b.Artifacts, b.Artifacts[0])
		}, 1},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			bundle, observed, digest := metadataBindingFixture()
			if test.change != nil {
				test.change(&bundle, &observed)
			}
			inventory := make([]rkcmodel.Artifact, test.inventoryCount)
			for i := range inventory {
				inventory[i] = observed
			}
			SanitizeBundleWithInventory(&bundle, []string{digest}, inventory)
			for _, artifact := range bundle.Artifacts {
				if artifact.SHA256 != redactionToken {
					t.Fatal("unbound or ambiguous digest was protected")
				}
			}
		})
	}
}

func TestMalformedBoundDigestAndUnknownEnumRemainUntrusted(t *testing.T) {
	bundle, observed, _ := metadataBindingFixture()
	invalid := "invalid-digest-value"
	observed.SHA256 = invalid
	bundle.Artifacts[0].SHA256 = invalid
	bundle.Nodes[0].Kind = "private-kind-value"
	SanitizeBundleWithInventory(&bundle, []string{invalid, bundle.Nodes[0].Kind}, []rkcmodel.Artifact{observed})
	if bundle.Artifacts[0].SHA256 != redactionToken || bundle.Nodes[0].Kind != redactionToken {
		t.Fatal("invalid metadata became trusted")
	}
	report := rkcmodel.ValidateBundle(bundle, rkcmodel.ValidationOptions{StrictVocabulary: true})
	if !report.HasErrors() {
		t.Fatal("strict validation was bypassed")
	}
}

func TestMissingInventoryDoesNotInferDigestTrust(t *testing.T) {
	bundle, _, digest := metadataBindingFixture()
	SanitizeBundleWithInventory(&bundle, []string{digest, "function"}, nil)
	if bundle.Artifacts[0].SHA256 != redactionToken || bundle.Nodes[0].Kind != "function" {
		t.Fatal("nil inventory inferred digest trust or lost public vocabulary")
	}
}

func TestProtectedStringsUseFieldIdentityNotEqualValues(t *testing.T) {
	digest := strings.Repeat("a", 64)
	a := rkcmodel.Artifact{ID: "a", Path: "a.go", Kind: "file", SizeBytes: 1, SHA256: digest}
	bundle := rkcmodel.Bundle{Artifacts: []rkcmodel.Artifact{a}, Nodes: []rkcmodel.Node{{Kind: "function"}}}
	protected := protectedCanonicalStrings(&bundle, []rkcmodel.Artifact{a})
	other := digest
	count := 0
	redactValue(reflect.ValueOf(&other), []string{digest}, &count, true, protected)
	if other != redactionToken || bundle.Artifacts[0].SHA256 != digest {
		t.Fatal("equal non-field value inherited metadata protection")
	}
}

// An attribute alias must never inherit canonical metadata authority. Such
// malformed in-memory input may lose its metadata and fail validation; it must
// not pass by leaving a credential-position pointer untouched.
func TestCredentialPointerAliasesFailClosedWithoutMetadataExemption(t *testing.T) {
	for _, withLiteral := range []bool{false, true} {
		bundle, observed, digest := metadataBindingFixture()
		bundle.Nodes[0].Attributes = make(map[string]any)
		bundle.Nodes[0].Attributes["api_key"] = &bundle.Artifacts[0].SHA256
		var literals []string
		if withLiteral {
			literals = []string{digest}
		}
		SanitizeBundleWithInventory(&bundle, literals, []rkcmodel.Artifact{observed})
		pointer := bundle.Nodes[0].Attributes["api_key"].(*string)
		if *pointer != redactionToken || bundle.Artifacts[0].SHA256 != redactionToken {
			t.Fatal("credential alias escaped or inherited metadata protection")
		}
		report := rkcmodel.ValidateBundle(bundle, rkcmodel.ValidationOptions{StrictVocabulary: true})
		if !report.HasErrors() {
			t.Fatal("alias-corrupted metadata passed strict validation")
		}
	}
}

func TestOrdinaryPointerAliasDoesNotInheritMetadataExemption(t *testing.T) {
	bundle, observed, digest := metadataBindingFixture()
	bundle.Nodes[0].Attributes = map[string]any{"ordinary_alias": &bundle.Artifacts[0].SHA256}
	SanitizeBundleWithInventory(&bundle, []string{digest}, []rkcmodel.Artifact{observed})
	if *bundle.Nodes[0].Attributes["ordinary_alias"].(*string) != redactionToken {
		t.Fatal("content alias inherited a canonical exemption")
	}
}
