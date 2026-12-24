package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBriefEndToEnd(t *testing.T) {
	repo, atlas, _ := makeScannedFixture(t)
	tmp := t.TempDir()
	tpl := filepath.Join(tmp, "notes.md")
	writeTestFile(t, tpl, "# Fixture\n\nA function {{lines Go 4 4}}. {{cite Doc}}\n")
	args := []string{"brief", "--dir", atlas, "--root", repo, "--template", tpl, "--prefix", "Demo", "--source", "Doc=README.md", "--source", "Go=main.go"}
	check, err := captureStdout(t, func() error { return run(append(args, "--check")) })
	if err != nil || !strings.Contains(check, "Demo-Sources.md") {
		t.Fatalf("check %s %v", check, err)
	}
	output := filepath.Join(tmp, "report")
	do := func() error { return run(append(args, "--out", output)) }
	wrote, err := captureStdout(t, do)
	if err != nil || wrote != check {
		t.Fatalf("write %s %v", wrote, err)
	}
	if err := do(); err == nil {
		t.Fatal("overwrote directory")
	}
	for _, fail := range [][]string{{"--out", filepath.Join(atlas, "bad")}, {"--out", output, "--check"}, {"--check", "--source", "Go=README.md"}, {"--max-sources", "0", "--check"}} {
		if err := run(append(args, fail...)); err == nil {
			t.Errorf("accepted %v", fail)
		}
	}
	files, err := os.ReadDir(output)
	if err != nil || len(files) != 2 {
		t.Fatalf("%v %v", files, err)
	}
	writeTestFile(t, filepath.Join(repo, "main.go"), "package changed")
	dst := filepath.Join(tmp, "stale")
	if err := run(append(args, "--out", dst)); err == nil {
		t.Fatal("accepted stale source")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatal("created output on validation failure")
	}
}
