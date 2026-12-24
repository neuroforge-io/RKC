package main

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/neuroforge-io/RKC/pkg/rkcmodel"
)

func TestLocateBatchFromAtlas(t *testing.T) {
	_, dir, _ := makeScannedFixture(t)
	text, err := captureStdout(t, func() error {
		return runLocate([]string{"--dir", dir, "--language", "Go", "--json", "Beta", "alpha", "Alpha", "Alpha"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var report locateReport
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatal(err)
	}
	if report.SnapshotID == "" || len(report.Results) != 4 {
		t.Fatalf("bad locate envelope: %s", text)
	}
	rows := report.Results
	if rows[0].Query != "Beta" || rows[0].Status != "unique" || rows[0].Total != 1 ||
		rows[1].Query != "alpha" || rows[1].Status != "missing" || rows[1].Total != 0 || rows[1].Matches == nil ||
		rows[2].Query != "Alpha" || len(rows[2].Matches) != 1 || !reflect.DeepEqual(rows[2], rows[3]) {
		t.Fatalf("batch order or cardinality: %s", text)
	}
	match := rows[2].Matches[0]
	if match.Path != "main.go" || match.StartLine != 4 || len(match.EvidenceIDs) == 0 || match.NodeID == "" {
		t.Fatalf("missing citation: %+v", match)
	}
	md, err := captureStdout(t, func() error {
		return runLocate([]string{"--dir", dir, "--limit", "1", match.QualifiedName})
	})
	if err != nil || !strings.Contains(md, "main.go#L4") || !strings.Contains(md, "unique") ||
		strings.Contains(md, "Alpha calls Beta") || strings.Contains(md, "return Beta()") {
		t.Fatalf("locate Markdown = %q, %v", md, err)
	}
}

func TestLocateStableTiesAndScope(t *testing.T) {
	node := func(id, file string, start, end int) rkcmodel.Node {
		return rkcmodel.Node{
			ID: id, Name: "Open", QualifiedName: id + ".Open", Kind: "method", Language: "go",
			Source:      &rkcmodel.SourceRange{Path: file, StartLine: start, EndLine: end},
			EvidenceIDs: []string{"z", "a"},
		}
	}
	bundle := rkcmodel.Bundle{Nodes: []rkcmodel.Node{
		node("z", "last.go", 1, 1),
		node("d", "first.go", 4, 5),
		node("c", "first.go", 2, 5),
		node("b", "first.go", 2, 3),
		node("a", "first.go", 2, 3),
		node("ts", "app.ts", 1, 2),
		node("uncited", "first.go", 1, 1),
		node("no-source", "first.go", 1, 1),
		node("other", "first.go", 1, 1),
	}}
	bundle.Nodes[0].QualifiedName = "Open"
	bundle.Nodes[5].Language = "typescript"
	bundle.Nodes[6].EvidenceIDs = nil
	bundle.Nodes[7].Source = nil
	bundle.Nodes[8].Kind = "class"
	names := []string{"Open", "a.Open", "Ope", "missing"}
	got := locateSymbols(bundle, names, "go", 1)
	row := got.Results[0]
	if row.Status != "ambiguous" || row.Total != 5 || !row.Truncated || len(row.Matches) != 1 || row.Matches[0].NodeID != "a" {
		t.Fatalf("ambiguous query collapsed or sorted incorrectly: %+v", row)
	}
	if got.Results[1].Status != "unique" || got.Results[1].Truncated ||
		got.Results[2].Status != "missing" || got.Results[3].Status != "missing" {
		t.Fatalf("expected exact name matching: %+v", got.Results)
	}
	if !slices.Equal(row.Matches[0].EvidenceIDs, []string{"a", "z"}) || bundle.Nodes[4].EvidenceIDs[0] != "z" {
		t.Error("evidence IDs must sort without modifying the atlas")
	}
	all := locateSymbols(bundle, names, "", 20)
	if all.Results[0].Total != 6 || all.Results[0].Truncated {
		t.Fatalf("unexpected cross-language count: %+v", all.Results[0])
	}
	slices.Reverse(bundle.Nodes)
	if !reflect.DeepEqual(all, locateSymbols(bundle, names, "", 20)) {
		t.Error("reversing atlas order changed output")
	}
}

func TestLocateEscapesAndRedacts(t *testing.T) {
	synthetic := "gh" + "p_" + strings.Repeat("Q", 32)
	bundle := rkcmodel.Bundle{Nodes: []rkcmodel.Node{{
		ID: "safe", Kind: "function", Name: "Run", EvidenceIDs: []string{"ev"},
		Source:    &rkcmodel.SourceRange{Path: "a\n## [link](x)<script>\x1b[31m/" + synthetic + ".go", StartLine: 1, EndLine: 7},
		Signature: "withheld-signature", Attributes: map[string]any{"body": "withheld-body"},
	}}}
	report := locateSymbols(bundle, []string{"Run", synthetic}, "", 1)
	jsonData, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	md := locateMarkdown(report)
	for _, text := range []string{string(jsonData), md} {
		if strings.Contains(text, synthetic) || strings.Contains(text, "withheld-") {
			t.Fatal("credential or source body leaked")
		}
	}
	for _, raw := range []string{"\n## [link]", "[link](x)", "<script>", "\x1b"} {
		if strings.Contains(md, raw) {
			t.Errorf("unsafe literal %q appeared in Markdown", raw)
		}
	}
	if !strings.Contains(md, "#L1-L7") {
		t.Errorf("lost multiline location: %s", md)
	}
}

func TestLocateRejectsInvalidArguments(t *testing.T) {
	for _, args := range [][]string{
		nil, {" "}, {"--limit", "0", "Foo"}, {"--limit", "1001", "Foo"},
		{"--snapshot", "abc", "Foo"}, {"--database", "db", "--dir", "atlas", "Foo"},
		{"--unknown"}, strings.Fields(strings.Repeat("name ", 513)),
	} {
		if err := runLocate(args); err == nil {
			t.Fatalf("accepted %d invalid arguments", len(args))
		}
	}
}
