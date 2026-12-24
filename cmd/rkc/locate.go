package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode"

	"github.com/neuroforge-io/RKC/internal/security/secrets"
	"github.com/neuroforge-io/RKC/pkg/rkcmodel"
)

type locateReport struct {
	SnapshotID string         `json:"snapshot_id"`
	Results    []locateResult `json:"results"`
}

type locateResult struct {
	Query     string        `json:"query"`
	Status    string        `json:"status"`
	Total     int           `json:"total"`
	Truncated bool          `json:"truncated"`
	Matches   []locateMatch `json:"matches"`
}

// Whitelist citation fields only. Signatures, attributes, evidence details and
// raw source text must not enter either the Markdown or JSON response.
type locateMatch struct {
	NodeID        string   `json:"node_id"`
	Name          string   `json:"name"`
	QualifiedName string   `json:"qualified_name"`
	Kind          string   `json:"kind"`
	Language      string   `json:"language"`
	Path          string   `json:"path"`
	StartLine     int      `json:"start_line"`
	EndLine       int      `json:"end_line"`
	EvidenceIDs   []string `json:"evidence_ids"`
}

func runLocate(args []string) error {
	fs := flag.NewFlagSet("locate", flag.ContinueOnError)
	dir := fs.String("dir", ".rkc", "generated RKC output directory")
	database := fs.String("database", "", "durable SQLite store (mutually exclusive with --dir)")
	snapshotID := fs.String("snapshot", "", "SQLite snapshot ID")
	repositoryID := fs.String("repository", "", "SQLite repository ID; selects its current snapshot")
	language := fs.String("language", "", "restrict results to one language, ignoring case")
	limit := fs.Int("limit", 20, "maximum matches per name (1–1000)")
	jsonOutput := fs.Bool("json", false, "print JSON instead of Markdown")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: rkc locate [options] NAME...\nFind cited functions and methods by exact short or qualified name.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 || fs.NArg() > 512 {
		return errors.New("locate requires 1–512 function or method names")
	}
	for _, name := range fs.Args() {
		if strings.TrimSpace(name) == "" {
			return errors.New("locate requires nonblank names")
		}
	}
	if *limit < 1 || *limit > 1000 {
		return errors.New("--limit must be between 1 and 1000")
	}
	dataset, err := loadSelectedDataset(context.Background(), *dir, *database, *snapshotID, *repositoryID, flagWasSet(fs, "dir"))
	if err != nil {
		return err
	}
	report := locateSymbols(dataset.Bundle, fs.Args(), *language, *limit)
	if *jsonOutput {
		return writeJSONStdout(report)
	}
	_, err = fmt.Fprint(os.Stdout, locateMarkdown(report))
	return err
}

// Index only requested names. A node can answer both a short and a qualified
// query, but must count just once if the two names coincide.
func locateSymbols(bundle rkcmodel.Bundle, names []string, language string, limit int) locateReport {
	byName := make(map[string][]*rkcmodel.Node, len(names))
	for _, name := range names {
		byName[name] = nil
	}
	for i := range bundle.Nodes {
		n := &bundle.Nodes[i]
		if (n.Kind != "function" && n.Kind != "method") || n.Source == nil ||
			n.Source.Path == "" || n.Source.StartLine < 1 || len(n.EvidenceIDs) == 0 ||
			(language != "" && !strings.EqualFold(n.Language, language)) {
			continue
		}
		if nodes, ok := byName[n.Name]; ok {
			byName[n.Name] = append(nodes, n)
		}
		if nodes, ok := byName[n.QualifiedName]; ok && n.Name != n.QualifiedName {
			byName[n.QualifiedName] = append(nodes, n)
		}
	}
	report := locateReport{SnapshotID: locateRedact(bundle.Snapshot.ID)}
	computed := make(map[string]locateResult, len(byName))
	for _, name := range names {
		result, ok := computed[name]
		if !ok {
			result = locateGroup(name, byName[name], limit)
			computed[name] = result
		}
		report.Results = append(report.Results, result)
	}
	return report
}

func locateGroup(name string, nodes []*rkcmodel.Node, limit int) locateResult {
	slices.SortFunc(nodes, func(a, b *rkcmodel.Node) int {
		return cmp.Or(
			strings.Compare(a.Source.Path, b.Source.Path),
			cmp.Compare(a.Source.StartLine, b.Source.StartLine),
			cmp.Compare(a.Source.EndLine, b.Source.EndLine),
			strings.Compare(a.ID, b.ID),
		)
	})
	n := min(len(nodes), limit)
	result := locateResult{
		Query: locateRedact(name), Total: len(nodes), Truncated: n < len(nodes),
		Matches: make([]locateMatch, n),
	}
	switch len(nodes) {
	case 0:
		result.Status = "missing"
	case 1:
		result.Status = "unique"
	default:
		result.Status = "ambiguous"
	}
	for i, node := range nodes[:n] {
		ids := make([]string, len(node.EvidenceIDs))
		for j, id := range node.EvidenceIDs {
			ids[j] = locateRedact(id)
		}
		slices.Sort(ids)
		result.Matches[i] = locateMatch{
			NodeID: locateRedact(node.ID), Name: locateRedact(node.Name),
			QualifiedName: locateRedact(node.QualifiedName), Kind: node.Kind,
			Language: locateRedact(node.Language), Path: locateRedact(node.Source.Path),
			StartLine: node.Source.StartLine, EndLine: node.Source.EndLine, EvidenceIDs: ids,
		}
	}
	return result
}

func locateRedact(s string) string {
	data := []byte(s)
	if findings := secrets.Scan(data); len(findings) != 0 {
		return string(secrets.Redact(data, findings))
	}
	return s
}

func locateMarkdown(report locateReport) string {
	field := func(s string) string {
		s = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return ' '
			}
			return r
		}, s)
		return markdownPlain(strings.ReplaceAll(s, "&", "&amp;"))
	}
	var out strings.Builder
	fmt.Fprintf(&out, "# RKC symbol locations\n\nSnapshot %s\n", field(report.SnapshotID))
	for _, result := range report.Results {
		fmt.Fprintf(&out, "\n## %s\n\n%s · showing %d of %d\n\n", field(result.Query), result.Status, len(result.Matches), result.Total)
		for _, m := range result.Matches {
			fmt.Fprintf(&out, "- %s · %s %s · %s#L%d", field(firstNonBlank(m.QualifiedName, m.Name)), field(m.Language), m.Kind, field(m.Path), m.StartLine)
			if m.EndLine > m.StartLine {
				fmt.Fprintf(&out, "-L%d", m.EndLine)
			}
			fmt.Fprintf(&out, " · %s · %s\n", field(m.NodeID), field(strings.Join(m.EvidenceIDs, ", ")))
		}
	}
	return out.String()
}
