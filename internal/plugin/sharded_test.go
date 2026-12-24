package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neuroforge-io/RKC/internal/model"
)

type shardedEchoRunner struct {
	calls atomic.Int32
}

func (r *shardedEchoRunner) Run(_ context.Context, _ pythonRunSpec, payload []byte, stdout, _ io.Writer) error {
	r.calls.Add(1)
	var req Request
	if err := json.Unmarshal(payload, &req); err != nil {
		return err
	}
	frag := model.Fragment{}
	for _, f := range req.Files {
		frag.Nodes = append(frag.Nodes, model.Node{
			ID:            "rkc:node:" + f.ID,
			Kind:          "module",
			Name:          filepath.Base(f.Path),
			QualifiedName: f.Path,
			ArtifactID:    f.ID,
		})
	}
	return json.NewEncoder(stdout).Encode(frag)
}

func TestRunPythonShardedDeterministicAndParallel(t *testing.T) {
	root := t.TempDir()
	files := make([]FileRef, 0, 7)
	for i := 6; i >= 0; i-- {
		rel := fmt.Sprintf("pkg/mod_%02d.py", i)
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		body := []byte(fmt.Sprintf("def fn_%d():\n    return %d\n", i, i))
		if err := os.WriteFile(full, body, 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(body)
		files = append(files, FileRef{
			ID:        fmt.Sprintf("art_%02d", i),
			Path:      rel,
			Language:  "python",
			SHA256:    hex.EncodeToString(sum[:]),
			SizeBytes: int64(len(body)),
		})
	}

	scriptPath := filepath.Join(t.TempDir(), "python_extractor.py")
	scriptBody := []byte("# stub\n")
	if err := os.WriteFile(scriptPath, scriptBody, 0o400); err != nil {
		t.Fatal(err)
	}
	scriptSum := sha256.Sum256(scriptBody)

	runner := &shardedEchoRunner{}
	opts := PythonOptions{
		Interpreter:          "python3",
		Script:               scriptPath,
		Timeout:              10 * time.Second,
		MemoryLimitMiB:       256,
		SwapLimitMiB:         64,
		ProcessLimit:         1,
		RequireSandbox:       true,
		DenyNetwork:          true,
		DenyProcessSpawn:     true,
		Builtin:              true,
		ExpectedScriptSHA256: hex.EncodeToString(scriptSum[:]),
		runner:               runner,
	}
	req := Request{SchemaVersion: "0.2.0", SnapshotID: "snap1", Root: root, Files: files}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := RunPythonSharded(cancelled, req, opts, 2); err != context.Canceled {
		t.Fatalf("cancelled extraction should not publish a partial fragment: %v", err)
	}
	first, err := RunPythonSharded(context.Background(), req, opts, 2)
	if err != nil {
		t.Fatalf("RunPythonSharded first: %v", err)
	}
	if runner.calls.Load() != 4 {
		t.Fatalf("expected 4 shard calls for 7 files with shardSize=2, got %d", runner.calls.Load())
	}
	if len(first.Nodes) != 7 {
		t.Fatalf("got %d nodes, want 7", len(first.Nodes))
	}

	second, err := RunPythonSharded(context.Background(), req, opts, 3)
	if err != nil {
		t.Fatalf("RunPythonSharded second: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("sharded output not deterministic across shard sizes:\nfirst=%+v\nsecond=%+v", first, second)
	}
}
