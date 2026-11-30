package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalStaticScanBuildsVerifiedAtlasWithoutHelpers(t *testing.T) {
	root, target := t.TempDir(), t.TempDir()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent/rkc-test")
	t.Setenv("RKC_HIGHER_PRIORITY_MARKERS", "rkc_test_unused_priority_marker")
	if err := os.WriteFile(filepath.Join(root, "proof.go"), []byte("package demo\nfunc CalibrateDetector() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "not_run.py"), []byte("raise RuntimeError('source must not execute')\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(target, "atlas")
	if err := run([]string{"scan", "--local-static", "--no-cache", "--runs-dir", filepath.Join(target, "runs"), "--out", out, root}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"check", "--coverage", filepath.Join(out, "coverage.json")}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"context", "--dir", out, "CalibrateDetector"}); err != nil {
		t.Fatal(err)
	}
	bundle, err := os.ReadFile(filepath.Join(out, "bundle.json"))
	if err != nil || !strings.Contains(string(bundle), "CalibrateDetector") {
		t.Fatalf("expected built-in Go syntax evidence, read error: %v", err)
	}
}

func TestLocalStaticScanRejectsBroaderExecutionAndUnlimitedInputs(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		options []string
		want    string
	}{
		{[]string{"--no-python=false"}, "cannot enable Python"},
		{[]string{"--no-git-metadata=false"}, "cannot enable Python"},
		{[]string{"--no-python=true", "--no-python=false"}, "cannot enable Python"},
		{[]string{"--python-plugin=do-not-run.py"}, "does not accept --python-plugin"},
		{[]string{"--scip-generate=python"}, "does not accept --scip-generate"},
		{[]string{"--allow-file-url"}, "does not accept --allow-file-url"},
		{[]string{"--unsafe-include-secret-values"}, "does not accept --unsafe-include-secret-values"},
		{[]string{"--stage-workers=3"}, "caps"},
		{[]string{"--stage-memory-mib=1024"}, "caps"},
		{[]string{"--max-files=0"}, "positive inventory limits"},
		{[]string{"--max-repository-bytes=0"}, "positive inventory limits"},
	} {
		t.Run(strings.Join(tc.options, "_"), func(t *testing.T) {
			args := append([]string{"scan", "--local-static"}, tc.options...)
			err := run(append(args, root))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("wanted %q, got %v", tc.want, err)
			}
		})
	}
	if err := run([]string{"scan", "--local-static", "https://example.invalid/test.git"}); err == nil || !strings.Contains(err.Error(), "inspect local repository") {
		t.Fatalf("remote source did not fail as a local directory: %v", err)
	}
}

func TestLocalStaticScanCannotBeSelectedByFlagValueOrOtherCommand(t *testing.T) {
	for _, args := range [][]string{
		{"scan", "--out", "--local-static", "."},
		{"quickstart", "--local-static", "."},
	} {
		if err := run(args); err == nil {
			t.Fatalf("unexpected static admission for %v", args)
		}
	}
}
