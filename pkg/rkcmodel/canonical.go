package rkcmodel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"sort"
	"strings"
	"time"
)

// StableID returns a deterministic, namespace-qualified identifier derived
// from the ordered parts. Parts are separated before hashing, so distinct part
// boundaries cannot collapse to the same input string.
func StableID(namespace string, parts ...string) string {
	key := namespace + "\x00" + strings.Join(parts, "\x00")
	sum := sha256.Sum256([]byte(key))
	return fmt.Sprintf("rkc:%s:%s", namespace, hex.EncodeToString(sum[:12]))
}

// ContentID returns the full SHA-256 content address for data, including the
// "sha256:" algorithm prefix used by the canonical model.
func ContentID(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// trimTrailingNLWriter streams bytes into a hash.Hash while stripping a single
// trailing '\n' emitted by json.Encoder.Encode so the resulting digest matches
// sha256.Sum256(json.Marshal(v)) without allocating a contiguous JSON buffer.
type trimTrailingNLWriter struct {
	h          hash.Hash
	hasPending bool
	pending    byte
}

func (w *trimTrailingNLWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if w.hasPending {
		if _, err := w.h.Write([]byte{w.pending}); err != nil {
			return 0, err
		}
	}
	if len(p) > 1 {
		if _, err := w.h.Write(p[:len(p)-1]); err != nil {
			return 0, err
		}
	}
	w.pending = p[len(p)-1]
	w.hasPending = true
	return len(p), nil
}

func (w *trimTrailingNLWriter) flush() {
	if w.hasPending && w.pending != '\n' {
		_, _ = w.h.Write([]byte{w.pending})
	}
	w.hasPending = false
}

// DigestJSON returns the lowercase SHA-256 digest of encoding/json's output for
// v. It returns an empty string when v cannot be marshaled; use CanonicalDigest
// for Bundle identity.
func DigestJSON(v any) string {
	tw := &trimTrailingNLWriter{h: sha256.New()}
	if err := json.NewEncoder(tw).Encode(v); err != nil {
		return ""
	}
	tw.flush()
	return hex.EncodeToString(tw.h.Sum(nil))
}

// SortBundle orders all canonical collections and stable ID lists. Map keys are
// sorted by encoding/json; slices must be sorted explicitly.
func SortBundle(bundle *Bundle) {
	sort.Slice(bundle.Artifacts, func(i, j int) bool {
		if bundle.Artifacts[i].Path == bundle.Artifacts[j].Path {
			return bundle.Artifacts[i].ID < bundle.Artifacts[j].ID
		}
		return bundle.Artifacts[i].Path < bundle.Artifacts[j].Path
	})
	sort.Slice(bundle.Nodes, func(i, j int) bool { return bundle.Nodes[i].ID < bundle.Nodes[j].ID })
	sort.Slice(bundle.Edges, func(i, j int) bool { return bundle.Edges[i].ID < bundle.Edges[j].ID })
	sort.Slice(bundle.Evidence, func(i, j int) bool { return bundle.Evidence[i].ID < bundle.Evidence[j].ID })
	sort.Slice(bundle.Diagnostics, func(i, j int) bool { return bundle.Diagnostics[i].ID < bundle.Diagnostics[j].ID })
	sort.Slice(bundle.Conflicts, func(i, j int) bool { return bundle.Conflicts[i].ID < bundle.Conflicts[j].ID })
	sort.Slice(bundle.Documents, func(i, j int) bool { return bundle.Documents[i].ID < bundle.Documents[j].ID })
	sort.Slice(bundle.Claims, func(i, j int) bool { return bundle.Claims[i].ID < bundle.Claims[j].ID })
	sort.Slice(bundle.Paths, func(i, j int) bool { return bundle.Paths[i].ID < bundle.Paths[j].ID })

	for i := range bundle.Nodes {
		sort.Strings(bundle.Nodes[i].EvidenceIDs)
	}
	for i := range bundle.Edges {
		bundle.Edges[i].Resolution = NormalizeResolution(bundle.Edges[i].Resolution)
		sort.Strings(bundle.Edges[i].EvidenceIDs)
	}
	for i := range bundle.Conflicts {
		sort.Strings(bundle.Conflicts[i].CandidateIDs)
		sort.Strings(bundle.Conflicts[i].EvidenceIDs)
	}
	for i := range bundle.Claims {
		sort.Strings(bundle.Claims[i].EvidenceIDs)
	}
	for i := range bundle.Documents {
		sort.Strings(bundle.Documents[i].SubjectIDs)
		sort.Slice(bundle.Documents[i].Sections, func(a, b int) bool {
			if bundle.Documents[i].Sections[a].Ordinal == bundle.Documents[i].Sections[b].Ordinal {
				return bundle.Documents[i].Sections[a].ID < bundle.Documents[i].Sections[b].ID
			}
			return bundle.Documents[i].Sections[a].Ordinal < bundle.Documents[i].Sections[b].Ordinal
		})
	}
}

// IsCanonicalDecodedBundle reports whether a Bundle produced by encoding/json
// already satisfies every ordering, omitted-container, and operational-metadata
// rule applied by CanonicalBundle. The JSON-decoded precondition matters because
// arbitrary programmatic map values can change type during canonicalization.
// The check is a read-only linear scan for bounded trust-boundary readers.
func IsCanonicalDecodedBundle(bundle Bundle) bool {
	if bundle.Snapshot.CreatedAt != (time.Time{}) || bundle.Snapshot.RootPath != "" {
		return false
	}
	if nonNilEmptyMap(bundle.Snapshot.Policy) || nonNilEmptyMap(bundle.Snapshot.Metadata) ||
		nonNilEmptyMap(bundle.Snapshot.Tool.Attributes) || nonNilEmptySlice(bundle.Conflicts) ||
		nonNilEmptySlice(bundle.Documents) || nonNilEmptySlice(bundle.Claims) || nonNilEmptySlice(bundle.Paths) {
		return false
	}
	for _, key := range []string{"host", "pid", "duration_ms"} {
		if _, ok := bundle.Snapshot.Metadata[key]; ok {
			return false
		}
	}
	if !sort.SliceIsSorted(bundle.Artifacts, func(i, j int) bool {
		if bundle.Artifacts[i].Path == bundle.Artifacts[j].Path {
			return bundle.Artifacts[i].ID < bundle.Artifacts[j].ID
		}
		return bundle.Artifacts[i].Path < bundle.Artifacts[j].Path
	}) ||
		!sort.SliceIsSorted(bundle.Nodes, func(i, j int) bool { return bundle.Nodes[i].ID < bundle.Nodes[j].ID }) ||
		!sort.SliceIsSorted(bundle.Edges, func(i, j int) bool { return bundle.Edges[i].ID < bundle.Edges[j].ID }) ||
		!sort.SliceIsSorted(bundle.Evidence, func(i, j int) bool { return bundle.Evidence[i].ID < bundle.Evidence[j].ID }) ||
		!sort.SliceIsSorted(bundle.Diagnostics, func(i, j int) bool { return bundle.Diagnostics[i].ID < bundle.Diagnostics[j].ID }) ||
		!sort.SliceIsSorted(bundle.Conflicts, func(i, j int) bool { return bundle.Conflicts[i].ID < bundle.Conflicts[j].ID }) ||
		!sort.SliceIsSorted(bundle.Documents, func(i, j int) bool { return bundle.Documents[i].ID < bundle.Documents[j].ID }) ||
		!sort.SliceIsSorted(bundle.Claims, func(i, j int) bool { return bundle.Claims[i].ID < bundle.Claims[j].ID }) ||
		!sort.SliceIsSorted(bundle.Paths, func(i, j int) bool { return bundle.Paths[i].ID < bundle.Paths[j].ID }) {
		return false
	}
	for _, node := range bundle.Nodes {
		if nonNilEmptySlice(node.EvidenceIDs) || nonNilEmptyMap(node.Attributes) || !sort.StringsAreSorted(node.EvidenceIDs) {
			return false
		}
	}
	for _, edge := range bundle.Edges {
		if nonNilEmptySlice(edge.EvidenceIDs) || nonNilEmptyMap(edge.Attributes) ||
			edge.Resolution != NormalizeResolution(edge.Resolution) || !sort.StringsAreSorted(edge.EvidenceIDs) {
			return false
		}
	}
	for _, artifact := range bundle.Artifacts {
		if nonNilEmptyMap(artifact.Attributes) {
			return false
		}
	}
	for _, evidence := range bundle.Evidence {
		if nonNilEmptyMap(evidence.Attributes) {
			return false
		}
	}
	for _, diagnostic := range bundle.Diagnostics {
		if nonNilEmptyMap(diagnostic.Attributes) {
			return false
		}
	}
	for _, conflict := range bundle.Conflicts {
		if nonNilEmptySlice(conflict.CandidateIDs) || nonNilEmptySlice(conflict.EvidenceIDs) ||
			nonNilEmptyMap(conflict.Attributes) || !sort.StringsAreSorted(conflict.CandidateIDs) ||
			!sort.StringsAreSorted(conflict.EvidenceIDs) {
			return false
		}
	}
	for _, claim := range bundle.Claims {
		if nonNilEmptyMap(claim.Attributes) || !sort.StringsAreSorted(claim.EvidenceIDs) {
			return false
		}
	}
	for _, document := range bundle.Documents {
		if nonNilEmptySlice(document.SubjectIDs) || nonNilEmptySlice(document.Sections) || nonNilEmptyMap(document.Attributes) ||
			!sort.StringsAreSorted(document.SubjectIDs) || !sort.SliceIsSorted(document.Sections, func(i, j int) bool {
			if document.Sections[i].Ordinal == document.Sections[j].Ordinal {
				return document.Sections[i].ID < document.Sections[j].ID
			}
			return document.Sections[i].Ordinal < document.Sections[j].Ordinal
		}) {
			return false
		}
		for _, section := range document.Sections {
			if nonNilEmptySlice(section.ClaimIDs) || nonNilEmptySlice(section.EvidenceIDs) || nonNilEmptyMap(section.Attributes) {
				return false
			}
		}
	}
	for _, path := range bundle.Paths {
		if nonNilEmptySlice(path.EvidenceIDs) || nonNilEmptyMap(path.Attributes) {
			return false
		}
	}
	return true
}

func nonNilEmptySlice[T any](values []T) bool {
	return values != nil && len(values) == 0
}

func nonNilEmptyMap[K comparable, V any](values map[K]V) bool {
	return values != nil && len(values) == 0
}

// CanonicalBundle returns a deep-enough copy for deterministic serialization,
// removing machine-local and clock-derived fields while preserving provenance.
// It returns the zero bundle for a non-serializable value; trust-boundary code
// should use CanonicalJSON so it can propagate the corresponding error.
func CanonicalBundle(bundle Bundle) Bundle {
	out, _ := canonicalBundle(bundle)
	return out
}

func canonicalBundle(bundle Bundle) (Bundle, error) {
	data, err := json.Marshal(bundle)
	if err != nil {
		return Bundle{}, fmt.Errorf("encode canonical bundle: %w", err)
	}
	var out Bundle
	if err := json.Unmarshal(data, &out); err != nil {
		return Bundle{}, fmt.Errorf("clone canonical bundle: %w", err)
	}
	out.Snapshot.CreatedAt = time.Time{}
	out.Snapshot.RootPath = ""
	if out.Snapshot.Metadata != nil {
		delete(out.Snapshot.Metadata, "host")
		delete(out.Snapshot.Metadata, "pid")
		delete(out.Snapshot.Metadata, "duration_ms")
	}
	SortBundle(&out)
	return out, nil
}

func cloneSlicePreservingNil[T any](in []T) []T {
	if in == nil {
		return nil
	}
	out := make([]T, len(in))
	copy(out, in)
	return out
}

func shallowCanonicalBundle(bundle Bundle) Bundle {
	out := bundle
	out.Snapshot.CreatedAt = time.Time{}
	out.Snapshot.RootPath = ""
	if len(bundle.Snapshot.Metadata) > 0 {
		meta := make(map[string]string, len(bundle.Snapshot.Metadata))
		for k, v := range bundle.Snapshot.Metadata {
			if k == "host" || k == "pid" || k == "duration_ms" {
				continue
			}
			meta[k] = v
		}
		if len(meta) > 0 {
			out.Snapshot.Metadata = meta
		} else {
			out.Snapshot.Metadata = nil
		}
	} else {
		out.Snapshot.Metadata = nil
	}
	out.Artifacts = cloneSlicePreservingNil(bundle.Artifacts)
	out.Nodes = cloneSlicePreservingNil(bundle.Nodes)
	for i := range out.Nodes {
		if len(out.Nodes[i].EvidenceIDs) > 1 {
			out.Nodes[i].EvidenceIDs = cloneSlicePreservingNil(out.Nodes[i].EvidenceIDs)
		}
	}
	out.Edges = cloneSlicePreservingNil(bundle.Edges)
	for i := range out.Edges {
		if len(out.Edges[i].EvidenceIDs) > 1 {
			out.Edges[i].EvidenceIDs = cloneSlicePreservingNil(out.Edges[i].EvidenceIDs)
		}
	}
	out.Evidence = cloneSlicePreservingNil(bundle.Evidence)
	out.Diagnostics = cloneSlicePreservingNil(bundle.Diagnostics)
	out.Conflicts = cloneSlicePreservingNil(bundle.Conflicts)
	for i := range out.Conflicts {
		if len(out.Conflicts[i].CandidateIDs) > 1 {
			out.Conflicts[i].CandidateIDs = cloneSlicePreservingNil(out.Conflicts[i].CandidateIDs)
		}
		if len(out.Conflicts[i].EvidenceIDs) > 1 {
			out.Conflicts[i].EvidenceIDs = cloneSlicePreservingNil(out.Conflicts[i].EvidenceIDs)
		}
	}
	out.Documents = cloneSlicePreservingNil(bundle.Documents)
	for i := range out.Documents {
		if len(out.Documents[i].SubjectIDs) > 1 {
			out.Documents[i].SubjectIDs = cloneSlicePreservingNil(out.Documents[i].SubjectIDs)
		}
		if len(out.Documents[i].Sections) > 1 {
			out.Documents[i].Sections = cloneSlicePreservingNil(out.Documents[i].Sections)
		}
	}
	out.Claims = cloneSlicePreservingNil(bundle.Claims)
	for i := range out.Claims {
		if len(out.Claims[i].EvidenceIDs) > 1 {
			out.Claims[i].EvidenceIDs = cloneSlicePreservingNil(out.Claims[i].EvidenceIDs)
		}
	}
	out.Paths = cloneSlicePreservingNil(bundle.Paths)
	SortBundle(&out)
	return out
}

// CanonicalJSON returns deterministic JSON for bundle after removing
// operational snapshot fields, normalizing resolutions, and sorting canonical
// collections. The input bundle is not mutated.
func CanonicalJSON(bundle Bundle) ([]byte, error) {
	data, err := json.Marshal(shallowCanonicalBundle(bundle))
	if err != nil {
		return nil, fmt.Errorf("encode canonical bundle: %w", err)
	}
	return data, nil
}

// CanonicalDigest returns the lowercase SHA-256 digest of CanonicalJSON via a
// streaming encoder without allocating a full JSON buffer. It returns an empty
// string when the bundle cannot be represented as JSON.
func CanonicalDigest(bundle Bundle) string {
	return DigestJSON(shallowCanonicalBundle(bundle))
}

// SortFragment applies the same deterministic ordering rules used by a full
// bundle to a plugin or built-in extractor fragment.
func SortFragment(fragment *Fragment) {
	bundle := Bundle{
		Artifacts:   fragment.Artifacts,
		Nodes:       fragment.Nodes,
		Edges:       fragment.Edges,
		Evidence:    fragment.Evidence,
		Diagnostics: fragment.Diagnostics,
		Conflicts:   fragment.Conflicts,
		Documents:   fragment.Documents,
		Claims:      fragment.Claims,
		Paths:       fragment.Paths,
	}
	SortBundle(&bundle)
	fragment.Artifacts = bundle.Artifacts
	fragment.Nodes = bundle.Nodes
	fragment.Edges = bundle.Edges
	fragment.Evidence = bundle.Evidence
	fragment.Diagnostics = bundle.Diagnostics
	fragment.Conflicts = bundle.Conflicts
	fragment.Documents = bundle.Documents
	fragment.Claims = bundle.Claims
	fragment.Paths = bundle.Paths
}
