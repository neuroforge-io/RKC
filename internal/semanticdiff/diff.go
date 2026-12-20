// Package semanticdiff compares two immutable repository snapshots at the
// artifact, logical-node, and relationship levels. It reports evidence-backed
// structural changes rather than a decorative pile of changed lines.
package semanticdiff

import (
	"sort"

	"github.com/neuroforge-io/RKC/internal/audit"
	"github.com/neuroforge-io/RKC/pkg/rkcmodel"
)

// Severity expresses the compatibility risk inferred from a logical node
// change; it is evidence for review prioritization, not a universal semantic-
// versioning verdict.
type Severity string

const (
	// SeverityInfo marks additions or changes with no detected public-risk rule.
	SeverityInfo Severity = "info"
	// SeverityRisk marks logical-name or implementation-semantic changes that
	// warrant review but are not proven public breakages.
	SeverityRisk Severity = "risk"
	// SeverityBreaking marks removal or incompatible modification of a public
	// surface under RKC's conservative rules.
	SeverityBreaking Severity = "breaking"
)

// ArtifactChange records an added, removed, or modified repository artifact;
// Fields names the canonical properties that differ for modifications.
type ArtifactChange struct {
	Kind   string             `json:"kind"`
	Before *rkcmodel.Artifact `json:"before,omitempty"`
	After  *rkcmodel.Artifact `json:"after,omitempty"`
	Fields []string           `json:"fields,omitempty"`
}

// NodeChange compares one logical graph entity across snapshots and retains the
// conservative severity plus human-readable classification reasons.
type NodeChange struct {
	Kind       string         `json:"kind"`
	Severity   Severity       `json:"severity"`
	LogicalKey string         `json:"logical_key"`
	Before     *rkcmodel.Node `json:"before,omitempty"`
	After      *rkcmodel.Node `json:"after,omitempty"`
	Fields     []string       `json:"fields,omitempty"`
	Reasons    []string       `json:"reasons,omitempty"`
}

// EdgeChange records a relationship addition, removal, or modification keyed
// by its kind and endpoints rather than snapshot-specific edge IDs.
type EdgeChange struct {
	Kind   string         `json:"kind"`
	Before *rkcmodel.Edge `json:"before,omitempty"`
	After  *rkcmodel.Edge `json:"after,omitempty"`
	Fields []string       `json:"fields,omitempty"`
}

// Summary contains exact counts derived from the report's change slices. Risk
// and breaking counts apply to node changes classified by this package.
type Summary struct {
	ArtifactsAdded    int `json:"artifacts_added"`
	ArtifactsRemoved  int `json:"artifacts_removed"`
	ArtifactsModified int `json:"artifacts_modified"`
	NodesAdded        int `json:"nodes_added"`
	NodesRemoved      int `json:"nodes_removed"`
	NodesModified     int `json:"nodes_modified"`
	EdgesAdded        int `json:"edges_added"`
	EdgesRemoved      int `json:"edges_removed"`
	EdgesModified     int `json:"edges_modified"`
	BreakingChanges   int `json:"breaking_changes"`
	RiskChanges       int `json:"risk_changes"`
}

// Tombstone records a retired repository artifact and its inferred live
// replacement (via exact SHA-256 move or canonical family stem match) so
// downstream agent memory indexes can evict stale paths and redirect cleanly.
type Tombstone struct {
	RetiredPath     string   `json:"retired_path"`
	ReplacementPath string   `json:"replacement_path,omitempty"`
	MatchMethod     string   `json:"match_method"`
	Confidence      float64  `json:"confidence"`
	RetiredSymbols  []string `json:"retired_symbols,omitempty"`
}

// Report is the deterministic semantic comparison between two immutable
// snapshots, with detailed changes and a summary computed from those details.
type Report struct {
	SchemaVersion string           `json:"schema_version"`
	FromSnapshot  string           `json:"from_snapshot"`
	ToSnapshot    string           `json:"to_snapshot"`
	Summary       Summary          `json:"summary"`
	Artifacts     []ArtifactChange `json:"artifacts"`
	Nodes         []NodeChange     `json:"nodes"`
	Edges         []EdgeChange     `json:"edges"`
	Tombstones    []Tombstone      `json:"tombstones,omitempty"`
}

// Compare matches artifacts by path, nodes by their most stable logical key,
// and edges by kind/endpoints. Results are deterministically ordered and input
// bundles are not mutated.
func Compare(before, after rkcmodel.Bundle) Report {
	report := Report{SchemaVersion: "1", FromSnapshot: before.Snapshot.ID, ToSnapshot: after.Snapshot.ID}
	report.Artifacts = compareArtifacts(before.Artifacts, after.Artifacts)
	report.Nodes = compareNodes(before.Nodes, after.Nodes)
	report.Edges = compareEdges(before.Edges, after.Edges)
	for _, change := range report.Artifacts {
		switch change.Kind {
		case "added":
			report.Summary.ArtifactsAdded++
		case "removed":
			report.Summary.ArtifactsRemoved++
		default:
			report.Summary.ArtifactsModified++
		}
	}
	for _, change := range report.Nodes {
		switch change.Kind {
		case "added":
			report.Summary.NodesAdded++
		case "removed":
			report.Summary.NodesRemoved++
		default:
			report.Summary.NodesModified++
		}
		switch change.Severity {
		case SeverityBreaking:
			report.Summary.BreakingChanges++
		case SeverityRisk:
			report.Summary.RiskChanges++
		}
	}
	for _, change := range report.Edges {
		switch change.Kind {
		case "added":
			report.Summary.EdgesAdded++
		case "removed":
			report.Summary.EdgesRemoved++
		default:
			report.Summary.EdgesModified++
		}
	}
	report.Tombstones = deriveTombstones(report.Artifacts, report.Nodes, after.Artifacts)
	return report
}

func deriveTombstones(
	artifactChanges []ArtifactChange,
	nodeChanges []NodeChange,
	afterArtifacts []rkcmodel.Artifact,
) []Tombstone {
	removedByPath := map[string]*rkcmodel.Artifact{}
	addedBySHA := map[string]string{}
	afterByFamily := map[string]string{}
	for _, ch := range artifactChanges {
		if ch.Kind == "removed" && ch.Before != nil {
			removedByPath[ch.Before.Path] = ch.Before
		} else if ch.Kind == "added" && ch.After != nil && ch.After.SHA256 != "" {
			if _, exists := addedBySHA[ch.After.SHA256]; !exists {
				addedBySHA[ch.After.SHA256] = ch.After.Path
			}
		}
	}
	if len(removedByPath) == 0 {
		return nil
	}
	for _, art := range afterArtifacts {
		if fam, ok := audit.CanonicalFamilyStem(art.Path); ok {
			if _, exists := afterByFamily[fam]; !exists {
				afterByFamily[fam] = art.Path
			}
		}
	}
	symsByPath := map[string][]string{}
	for _, nch := range nodeChanges {
		if nch.Kind == "removed" && nch.Before != nil && nch.Before.Source != nil {
			p := nch.Before.Source.Path
			if _, isRemoved := removedByPath[p]; isRemoved && nch.Before.Name != "" {
				symsByPath[p] = append(symsByPath[p], nch.Before.Name)
			}
		}
	}
	paths := make([]string, 0, len(removedByPath))
	for p := range removedByPath {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	out := make([]Tombstone, 0, len(paths))
	for _, p := range paths {
		art := removedByPath[p]
		repPath := ""
		method := "deleted"
		conf := 0.0
		if art.SHA256 != "" {
			if movedTo, ok := addedBySHA[art.SHA256]; ok {
				repPath = movedTo
				method = "sha256_move"
				conf = 1.0
			}
		}
		if repPath == "" {
			if fam, ok := audit.CanonicalFamilyStem(p); ok {
				if canon, found := afterByFamily[fam]; found {
					repPath = canon
					method = "family_consolidation"
					conf = 0.85
				}
			}
		}
		syms := symsByPath[p]
		sort.Strings(syms)
		out = append(out, Tombstone{
			RetiredPath:     p,
			ReplacementPath: repPath,
			MatchMethod:     method,
			Confidence:      conf,
			RetiredSymbols:  syms,
		})
	}
	return out
}

func compareArtifacts(before, after []rkcmodel.Artifact) []ArtifactChange {
	beforeByPath := map[string]rkcmodel.Artifact{}
	afterByPath := map[string]rkcmodel.Artifact{}
	for _, artifact := range before {
		beforeByPath[artifact.Path] = artifact
	}
	for _, artifact := range after {
		afterByPath[artifact.Path] = artifact
	}
	keys := unionKeys(beforeByPath, afterByPath)
	var changes []ArtifactChange
	for _, key := range keys {
		left, leftOK := beforeByPath[key]
		right, rightOK := afterByPath[key]
		switch {
		case !leftOK:
			value := right
			changes = append(changes, ArtifactChange{Kind: "added", After: &value})
		case !rightOK:
			value := left
			changes = append(changes, ArtifactChange{Kind: "removed", Before: &value})
		default:
			fields := artifactFields(left, right)
			if len(fields) > 0 {
				l, r := left, right
				changes = append(changes, ArtifactChange{Kind: "modified", Before: &l, After: &r, Fields: fields})
			}
		}
	}
	return changes
}

func compareNodes(before, after []rkcmodel.Node) []NodeChange {
	beforeByKey := map[string]rkcmodel.Node{}
	afterByKey := map[string]rkcmodel.Node{}
	for _, node := range before {
		beforeByKey[nodeKey(node)] = node
	}
	for _, node := range after {
		afterByKey[nodeKey(node)] = node
	}
	keys := unionKeys(beforeByKey, afterByKey)
	var changes []NodeChange
	for _, key := range keys {
		left, leftOK := beforeByKey[key]
		right, rightOK := afterByKey[key]
		switch {
		case !leftOK:
			value := right
			changes = append(changes, NodeChange{Kind: "added", Severity: SeverityInfo, LogicalKey: key, After: &value})
		case !rightOK:
			value := left
			severity, reasons := classifyNodeRemoval(left)
			changes = append(changes, NodeChange{Kind: "removed", Severity: severity, LogicalKey: key, Before: &value, Reasons: reasons})
		default:
			fields := nodeFields(left, right)
			if len(fields) > 0 {
				severity, reasons := classifyNodeModification(left, right, fields)
				l, r := left, right
				changes = append(changes, NodeChange{Kind: "modified", Severity: severity, LogicalKey: key, Before: &l, After: &r, Fields: fields, Reasons: reasons})
			}
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].Severity == changes[j].Severity {
			return changes[i].LogicalKey < changes[j].LogicalKey
		}
		return severityRank(changes[i].Severity) > severityRank(changes[j].Severity)
	})
	return changes
}

func compareEdges(before, after []rkcmodel.Edge) []EdgeChange {
	beforeByKey := map[string]rkcmodel.Edge{}
	afterByKey := map[string]rkcmodel.Edge{}
	for _, edge := range before {
		beforeByKey[edgeKey(edge)] = edge
	}
	for _, edge := range after {
		afterByKey[edgeKey(edge)] = edge
	}
	keys := unionKeys(beforeByKey, afterByKey)
	var changes []EdgeChange
	for _, key := range keys {
		left, leftOK := beforeByKey[key]
		right, rightOK := afterByKey[key]
		switch {
		case !leftOK:
			value := right
			changes = append(changes, EdgeChange{Kind: "added", After: &value})
		case !rightOK:
			value := left
			changes = append(changes, EdgeChange{Kind: "removed", Before: &value})
		default:
			fields := edgeFields(left, right)
			if len(fields) > 0 {
				l, r := left, right
				changes = append(changes, EdgeChange{Kind: "modified", Before: &l, After: &r, Fields: fields})
			}
		}
	}
	return changes
}

func nodeKey(node rkcmodel.Node) string {
	if node.LogicalID != "" {
		return node.LogicalID
	}
	if node.QualifiedName != "" {
		return node.Language + "\x00" + node.Kind + "\x00" + node.QualifiedName
	}
	return node.ID
}
func edgeKey(edge rkcmodel.Edge) string { return edge.Kind + "\x00" + edge.From + "\x00" + edge.To }

func artifactFields(left, right rkcmodel.Artifact) []string {
	var fields []string
	if left.SHA256 != right.SHA256 {
		fields = append(fields, "content")
	}
	if left.Status != right.Status {
		fields = append(fields, "status")
	}
	if left.Language != right.Language {
		fields = append(fields, "language")
	}
	if left.MediaType != right.MediaType {
		fields = append(fields, "media_type")
	}
	if left.Generated != right.Generated {
		fields = append(fields, "generated")
	}
	if left.Vendored != right.Vendored {
		fields = append(fields, "vendored")
	}
	return fields
}
func nodeFields(left, right rkcmodel.Node) []string {
	var fields []string
	if left.Name != right.Name {
		fields = append(fields, "name")
	}
	if left.QualifiedName != right.QualifiedName {
		fields = append(fields, "qualified_name")
	}
	if left.Signature != right.Signature {
		fields = append(fields, "signature")
	}
	if left.Visibility != right.Visibility {
		fields = append(fields, "visibility")
	}
	if left.PublicSurface != right.PublicSurface {
		fields = append(fields, "public_surface")
	}
	if left.ArtifactID != right.ArtifactID {
		fields = append(fields, "artifact")
	}
	if left.SemanticHash != right.SemanticHash {
		fields = append(fields, "semantic_hash")
	}
	return fields
}
func edgeFields(left, right rkcmodel.Edge) []string {
	var fields []string
	if rkcmodel.NormalizeResolution(left.Resolution) != rkcmodel.NormalizeResolution(right.Resolution) {
		fields = append(fields, "resolution")
	}
	if left.Confidence != right.Confidence {
		fields = append(fields, "confidence")
	}
	if left.Producer != right.Producer {
		fields = append(fields, "producer")
	}
	return fields
}

func classifyNodeRemoval(node rkcmodel.Node) (Severity, []string) {
	if isPublic(node) {
		return SeverityBreaking, []string{"public symbol removed"}
	}
	return SeverityInfo, nil
}
func classifyNodeModification(before, after rkcmodel.Node, fields []string) (Severity, []string) {
	fieldSet := stringSet(fields)
	var reasons []string
	severity := SeverityInfo
	if isPublic(before) && fieldSet["signature"] {
		severity = SeverityBreaking
		reasons = append(reasons, "public signature changed")
	}
	if isPublic(before) && !isPublic(after) {
		severity = SeverityBreaking
		reasons = append(reasons, "public symbol became non-public")
	}
	if fieldSet["qualified_name"] && severity != SeverityBreaking {
		severity = SeverityRisk
		reasons = append(reasons, "logical name changed")
	}
	if fieldSet["semantic_hash"] && severity == SeverityInfo {
		severity = SeverityRisk
		reasons = append(reasons, "implementation semantics changed")
	}
	return severity, reasons
}
func isPublic(node rkcmodel.Node) bool {
	return node.PublicSurface || node.Visibility == "public" || node.Visibility == "exported"
}
func severityRank(value Severity) int {
	switch value {
	case SeverityBreaking:
		return 3
	case SeverityRisk:
		return 2
	default:
		return 1
	}
}
func stringSet(values []string) map[string]bool {
	output := map[string]bool{}
	for _, value := range values {
		output[value] = true
	}
	return output
}

func unionKeys[V any](left, right map[string]V) []string {
	seen := map[string]struct{}{}
	for key := range left {
		seen[key] = struct{}{}
	}
	for key := range right {
		seen[key] = struct{}{}
	}
	keys := make([]string, 0, len(seen))
	for key := range seen {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
