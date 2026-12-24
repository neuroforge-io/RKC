package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/neuroforge-io/RKC/internal/inventory"
	"github.com/neuroforge-io/RKC/internal/workspace"
)

func noCaptureWorkspaceFixture(t *testing.T) (workspace.Source, *workspace.Store, string) {
	t.Helper()
	parent := workspaceTestTempDir(t)
	sourcePath, root := filepath.Join(parent, "source"), filepath.Join(parent, "workspace")
	writeTestFile(t, filepath.Join(sourcePath, "README.md"), "# Before\n")
	store, err := workspace.Open(filepath.Join(root, "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	source := workspace.Source{
		ID: "sample", Label: "Sample", Kind: "local", LocalPath: sourcePath,
		Limits: workspace.DefaultLimits(), Excludes: inventory.DefaultExclusions(),
	}
	if err := store.Add(source); err != nil {
		t.Fatal(err)
	}
	return source, store, root
}

func noCaptureHasArgument(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func noCaptureArgumentValue(t *testing.T, args []string, flag string) string {
	t.Helper()
	for index, arg := range args {
		if arg == flag && index+1 < len(args) {
			return args[index+1]
		}
	}
	t.Fatalf("missing %s", flag)
	return ""
}

func TestWorkspaceNoCaptureUsesLiveRootWithoutCreatingCapture(t *testing.T) {
	source, _, root := noCaptureWorkspaceFixture(t)
	stop := errors.New("mock scan stopped before exports")
	called := false
	_, err := compileWorkspaceSourceUsingOptions(t.Context(), source, filepath.Join(root, "generations"),
		workspaceCompileOptions{NoSourceCapture: true, NoCache: true},
		func(_ context.Context, args []string) error {
			called = true
			if args[len(args)-1] != source.LocalPath || !noCaptureHasArgument(args, "--no-cache") {
				t.Fatalf("live-root or no-cache arguments differ: %v", args)
			}
			generation := filepath.Dir(noCaptureArgumentValue(t, args, "--out"))
			if _, err := os.Stat(filepath.Join(generation, "capture")); !os.IsNotExist(err) {
				t.Fatal("in-place mode created a source capture", err)
			}
			return stop
		})
	if !called || !errors.Is(err, stop) {
		t.Fatal("mock scan did not run against the source", err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "generations"))
	if err != nil || len(entries) != 0 {
		t.Fatal("failed new generation was not discarded", err)
	}
}

func TestWorkspaceDefaultStillCapturesAndUsesOriginalCachePolicy(t *testing.T) {
	source, _, root := noCaptureWorkspaceFixture(t)
	stop := errors.New("default capture witness")
	called := false
	_, err := compileWorkspaceSourceUsing(t.Context(), source, filepath.Join(root, "generations"),
		func(_ context.Context, args []string) error {
			called = true
			scanRoot := args[len(args)-1]
			if scanRoot == source.LocalPath || noCaptureHasArgument(args, "--no-cache") {
				t.Fatalf("legacy defaults changed: %v", args)
			}
			if filepath.Base(filepath.Dir(scanRoot)) != "capture" {
				t.Fatalf("default scan did not use capture: %s", scanRoot)
			}
			contents, err := os.ReadFile(filepath.Join(scanRoot, "README.md"))
			if err != nil || string(contents) != "# Before\n" {
				t.Fatal("capture does not preserve fixture bytes", err)
			}
			return stop
		})
	if !called || !errors.Is(err, stop) {
		t.Fatal("default witness did not execute", err)
	}
}

func TestWorkspaceNoCaptureRejectsChangedSourceAndRetainsLastGood(t *testing.T) {
	source, store, root := noCaptureWorkspaceFixture(t)
	options := workspaceCompileOptions{NoSourceCapture: true, NoCache: true}
	compile := func(ctx context.Context, source workspace.Source, generations string) (*workspace.Active, error) {
		return compileWorkspaceSourceUsingOptions(ctx, source, generations, options, runScanContext)
	}
	_, err := captureStdout(t, func() error { return store.Refresh(t.Context(), source.ID, compile) })
	if err != nil {
		t.Fatal("initial synthetic in-place export failed", err)
	}
	prior := *store.Registry.Sources[0].Active
	priorBytes, err := os.ReadFile(filepath.Join(prior.AtlasPath, "bundle.json"))
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(source.LocalPath, "README.md"), "# Changed before scan\n")
	_, err = captureStdout(t, func() error {
		return store.Refresh(t.Context(), source.ID, func(ctx context.Context, current workspace.Source, generations string) (*workspace.Active, error) {
			return compileWorkspaceSourceUsingOptions(ctx, current, generations, options, func(ctx context.Context, args []string) error {
				if err := runScanContext(ctx, args); err != nil {
					return err
				}
				writeTestFile(t, filepath.Join(source.LocalPath, "README.md"), "# Changed after scan\n")
				return nil
			})
		})
	})
	var changed *workspace.RefreshError
	if !errors.As(err, &changed) || changed.Code != "source_changed" {
		t.Fatal("source change did not fail closed", err)
	}
	current := store.Registry.Sources[0]
	if current.Active == nil || current.Active.Generation != prior.Generation || current.Previous != nil || current.Freshness.Status != "error" {
		t.Fatal("in-place failure replaced the last good generation")
	}
	afterBytes, err := os.ReadFile(filepath.Join(prior.AtlasPath, "bundle.json"))
	if err != nil || !reflect.DeepEqual(priorBytes, afterBytes) {
		t.Fatal("last good export bytes changed", err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "generations"))
	if err != nil || len(entries) != 1 || entries[0].Name() != prior.Generation {
		t.Fatal("failed in-place generation was retained", err)
	}
}

func TestWorkspaceNoCaptureRejectsRootIdentityReplacement(t *testing.T) {
	source, _, root := noCaptureWorkspaceFixture(t)
	_, err := captureStdout(t, func() error {
		_, err := compileWorkspaceSourceUsingOptions(t.Context(), source, filepath.Join(root, "generations"),
			workspaceCompileOptions{NoSourceCapture: true, NoCache: true},
			func(ctx context.Context, args []string) error {
				if err := runScanContext(ctx, args); err != nil {
					return err
				}
				if err := os.Rename(source.LocalPath, source.LocalPath+"-moved"); err != nil {
					t.Fatal(err)
				}
				writeTestFile(t, filepath.Join(source.LocalPath, "README.md"), "# Before\n")
				return nil
			})
		return err
	})
	var changed *workspace.RefreshError
	if !errors.As(err, &changed) || changed.Code != "source_changed" {
		t.Fatal("same-content root replacement was accepted", err)
	}
}

func TestWorkspaceNoCaptureRejectsSymlinkTraversalBeforeScan(t *testing.T) {
	for _, ancestor := range []bool{false, true} {
		t.Run(map[bool]string{false: "root", true: "ancestor"}[ancestor], func(t *testing.T) {
			source, _, root := noCaptureWorkspaceFixture(t)
			link := filepath.Join(filepath.Dir(source.LocalPath), "linked")
			if ancestor {
				if err := os.Symlink(filepath.Dir(source.LocalPath), link); err != nil {
					t.Fatal(err)
				}
				source.LocalPath = filepath.Join(link, filepath.Base(source.LocalPath))
			} else {
				if err := os.Symlink(source.LocalPath, link); err != nil {
					t.Fatal(err)
				}
				source.LocalPath = link
			}
			called := false
			_, err := compileWorkspaceSourceUsingOptions(t.Context(), source, filepath.Join(root, "generations"),
				workspaceCompileOptions{NoSourceCapture: true},
				func(context.Context, []string) error { called = true; return nil })
			if err == nil || called {
				t.Fatal("symlink-traversing source reached compilation", err)
			}
		})
	}
}

func TestWorkspaceNoCaptureRejectsRemoteBeforeAcquisition(t *testing.T) {
	called := false
	_, err := compileWorkspaceSourceUsingOptions(t.Context(),
		workspace.Source{Kind: "git", RemoteURL: "https://invalid.invalid/no-acquisition.git"},
		"/not-used", workspaceCompileOptions{NoSourceCapture: true},
		func(context.Context, []string) error { called = true; return nil })
	if err == nil || called || !strings.Contains(err.Error(), "requires a local source") {
		t.Fatal("no-capture mode attempted remote acquisition", err)
	}
}

func TestWorkspaceWatchArgumentsPreserveExplicitFlagsAndDefaults(t *testing.T) {
	for _, item := range []struct {
		name    string
		options workspaceCompileOptions
		want    []string
	}{
		{"default", workspaceCompileOptions{}, []string{"sync", "--workspace", "/workspace", "--timeout", "2m0s", "sample"}},
		{"no-capture", workspaceCompileOptions{NoSourceCapture: true}, []string{"sync", "--workspace", "/workspace", "--timeout", "2m0s", "--no-source-capture", "sample"}},
		{"no-cache", workspaceCompileOptions{NoCache: true}, []string{"sync", "--workspace", "/workspace", "--timeout", "2m0s", "--no-cache", "sample"}},
		{"both", workspaceCompileOptions{NoSourceCapture: true, NoCache: true}, []string{"sync", "--workspace", "/workspace", "--timeout", "2m0s", "--no-source-capture", "--no-cache", "sample"}},
		{"no-prune", workspaceCompileOptions{NoPrune: true}, []string{"sync", "--workspace", "/workspace", "--timeout", "2m0s", "--no-prune", "sample"}},
		{"all-controls", workspaceCompileOptions{NoSourceCapture: true, NoCache: true, NoPrune: true}, []string{"sync", "--workspace", "/workspace", "--timeout", "2m0s", "--no-source-capture", "--no-cache", "--no-prune", "sample"}},
	} {
		t.Run(item.name, func(t *testing.T) {
			if got := workspaceSyncArguments("/workspace", 2*time.Minute, "sample", item.options); !reflect.DeepEqual(got, item.want) {
				t.Fatalf("watch sync options differ: %v", got)
			}
		})
	}
	if got := workspaceSyncArguments("/workspace", time.Minute, "", workspaceCompileOptions{}); len(got) != 5 {
		t.Fatal("empty selector appended a positional argument", got)
	}
}

func TestWorkspaceAdmissionAcceptsOnlyExplicitRestrictiveFlags(t *testing.T) {
	for _, args := range [][]string{
		{"sync", "--no-source-capture", "--workspace", "/workspace", "sample"},
		{"sync", "--no-cache", "--workspace", "/workspace", "sample"},
		{"sync", "--no-prune", "--workspace", "/workspace", "sample"},
		{"sync", "--no-prune=true", "--workspace", "/workspace", "sample"},
		{"sync", "--no-prune=false", "--workspace", "/workspace", "sample"},
		{"sync", "--no-source-capture=true", "--no-cache=true", "--workspace", "/workspace", "sample"},
		{"sync", "--no-source-capture=false", "--no-cache=false", "--workspace", "/workspace", "sample"},
	} {
		if help, err := validateDirectCommandAdmission("workspace", args); err != nil || help {
			t.Fatalf("restrictive workspace arguments were refused: %v, %v", args, err)
		}
	}
	for _, test := range []struct {
		command string
		args    []string
	}{
		{"workspace", []string{"sync", "--no-source-capture", "--not-a-workspace-flag"}},
		{"workspace", []string{"sync", "--no-cache", "--disable-resource-guard"}},
		{"scip", []string{"generate", "--no-source-capture"}},
		{"workspace", []string{"sync", "--no-prune", "--prune-all"}},
		{"scip", []string{"generate", "--no-prune"}},
	} {
		if _, err := validateDirectCommandAdmission(test.command, test.args); err == nil {
			t.Fatalf("unrelated admission flag accepted: %s %v", test.command, test.args)
		}
	}
}

func TestWorkspaceNewFlagsRejectInvalidBooleanBeforeOpeningWorkspace(t *testing.T) {
	for _, flag := range []string{"no-source-capture", "no-cache", "no-prune"} {
		t.Run("sync-"+flag, func(t *testing.T) {
			err := runWorkspaceSyncContext(t.Context(), []string{"sync", "--" + flag + "=invalid"})
			if err == nil || !strings.Contains(err.Error(), "invalid") {
				t.Fatal("sync accepted invalid boolean", err)
			}
		})
		t.Run("watch-"+flag, func(t *testing.T) {
			err := runWorkspaceWatch(t.Context(), []string{"--" + flag + "=invalid"})
			if err == nil || !strings.Contains(err.Error(), "invalid") {
				t.Fatal("watch accepted invalid boolean", err)
			}
		})
	}
}

func noPruneWorkspaceFixture(t *testing.T) (workspace.Source, string, workspace.Active, string, []byte) {
	t.Helper()
	source, store, root := noCaptureWorkspaceFixture(t)
	_, err := captureStdout(t, func() error {
		return store.Refresh(t.Context(), source.ID, func(ctx context.Context, current workspace.Source, generations string) (*workspace.Active, error) {
			return compileWorkspaceSourceUsingOptions(ctx, current, generations,
				workspaceCompileOptions{NoSourceCapture: true, NoCache: true}, runScanContext)
		})
	})
	if err != nil {
		t.Fatal("initial synthetic last-good export failed", err)
	}
	if store.Registry.Sources[0].Active == nil {
		t.Fatal("synthetic source has no last-good export")
	}
	active := *store.Registry.Sources[0].Active
	bundle, err := os.ReadFile(filepath.Join(active.AtlasPath, "bundle.json"))
	if err != nil {
		t.Fatal(err)
	}
	eligible, err := workspace.CreateGeneration(filepath.Join(root, "generations"), source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return source, root, active, eligible, bundle
}

func noPruneCheckLastGood(t *testing.T, root string, active workspace.Active, eligible string, bundle []byte, keep bool, wantStatus string) {
	t.Helper()
	registry, err := workspace.Load(filepath.Join(root, "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	current := registry.Sources[0]
	if current.Active == nil || !reflect.DeepEqual(*current.Active, active) || current.Previous != nil || current.Freshness.Status != wantStatus {
		t.Fatal("prune selection changed active, previous, or quality status")
	}
	after, err := os.ReadFile(filepath.Join(active.AtlasPath, "bundle.json"))
	if err != nil || !reflect.DeepEqual(bundle, after) {
		t.Fatal("last-good bundle bytes changed", err)
	}
	_, err = os.Stat(eligible)
	if keep && err != nil {
		t.Fatal("explicit no-prune removed an eligible old generation", err)
	}
	if !keep && !os.IsNotExist(err) {
		t.Fatal("default or explicit-false prune did not remove eligible old generation", err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "generations"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{active.Generation: true}
	if keep {
		want[filepath.Base(eligible)] = true
	}
	if len(entries) != len(want) {
		t.Fatal("new/failed staging generation was unexpectedly retained", len(entries), want)
	}
	for _, entry := range entries {
		if !want[entry.Name()] {
			t.Fatal("unexpected generation remains", entry.Name())
		}
	}
}

func TestWorkspaceNoPruneRetainsEligibleGenerationAfterSuccessfulSync(t *testing.T) {
	for _, test := range []struct {
		name string
		flag string
		keep bool
	}{
		{"explicit", "--no-prune", true},
		{"explicit-true", "--no-prune=true", true},
		{"default", "", false},
		{"explicit-false", "--no-prune=false", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			source, root, active, eligible, bundle := noPruneWorkspaceFixture(t)
			args := []string{"sync", "--workspace", root, "--no-source-capture", "--no-cache"}
			if test.flag != "" {
				args = append(args, test.flag)
			}
			args = append(args, source.ID)
			_, err := captureStdout(t, func() error { return runWorkspaceSyncContext(t.Context(), args) })
			if err != nil {
				t.Fatal("unchanged-source synthetic sync failed", err)
			}
			noPruneCheckLastGood(t, root, active, eligible, bundle, test.keep, "current")
		})
	}
}

func TestWorkspaceNoPruneRetainsEligibleGenerationAfterQualityFailure(t *testing.T) {
	for _, test := range []struct {
		name string
		flag string
		keep bool
	}{
		{"explicit", "--no-prune", true},
		{"explicit-true", "--no-prune=true", true},
		{"default", "", false},
		{"explicit-false", "--no-prune=false", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			source, root, active, eligible, bundle := noPruneWorkspaceFixture(t)
			// A synthetic finding must still fail the existing quality gate.
			// No literal is a credential or granted access.
			writeTestFile(t, filepath.Join(source.LocalPath, "credentials.txt"),
				"api_key = \""+strings.Repeat("synthetic", 4)+"\"\n")
			args := []string{"sync", "--workspace", root, "--no-source-capture", "--no-cache"}
			if test.flag != "" {
				args = append(args, test.flag)
			}
			args = append(args, source.ID)
			_, err := captureStdout(t, func() error { return runWorkspaceSyncContext(t.Context(), args) })
			if err == nil {
				t.Fatal("no-prune bypassed the synthetic secret/quality rejection")
			}
			registry, loadErr := workspace.Load(filepath.Join(root, "registry.json"))
			if loadErr != nil || registry.Sources[0].Freshness.ErrorCode != "quality_failed" {
				t.Fatal("quality failure was not preserved", err, loadErr)
			}
			noPruneCheckLastGood(t, root, active, eligible, bundle, test.keep, "error")
		})
	}
}
