package brief

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/neuroforge-io/RKC/pkg/rkcmodel"
)

func briefFixture(t *testing.T) (rkcmodel.Bundle, Options) {
	t.Helper()
	root := t.TempDir()
	bundle := rkcmodel.Bundle{
		Snapshot: rkcmodel.Snapshot{
			ID: "rkc:snapshot:0123456789abcdef01234567", RootPath: root,
			SchemaVersion: rkcmodel.SchemaVersion,
		},
	}
	opts := Options{Root: root, Sources: map[string]string{}, Template: []byte("# Report\n\n{{cite A}}\n")}
	for _, row := range []struct{ alias, path, body string }{
		{"A", "results.json", "{\n  \"a\": 4, \"b\": 7, \"n\": 9007199254740993,\n  \"detail\": \"withheld-record\"\n}\n"},
		{"B", "methods.txt", "withheld-method\nwithheld-example\n"},
		{"C", "unused.txt", "withheld-note\n"},
	} {
		data := []byte(row.body)
		if err := os.WriteFile(filepath.Join(root, row.path), data, 0o600); err != nil {
			t.Fatal(err)
		}
		opts.Sources[row.alias] = row.path
		bundle.Artifacts = append(bundle.Artifacts, rkcmodel.Artifact{
			ID: row.alias, Path: row.path, Status: "text", Text: true, Kind: "file",
			SizeBytes: int64(len(data)), LineCount: strings.Count(row.body, "\n"),
			SHA256: fmt.Sprintf("%x", sha256.Sum256(data)),
		})
	}
	return bundle, opts
}

func TestBuildCitationsAndMetrics(t *testing.T) {
	bundle, opts := briefFixture(t)
	opts.Template = []byte(`# Results

Method {{lines B 1 2}}. Repeated citation {{cite B}}.
Verified{{check A /a 4}}. Sample {{num A /n}}. Rate {{pct A /a /b 2}}. {{cite A}}
`)
	files, err := Build(bundle, opts)
	if err != nil || len(files) != 2 {
		t.Fatalf("got %d files and error %v, want one brief and one register", len(files), err)
	}
	again, err := Build(bundle, opts)
	if err != nil || !reflect.DeepEqual(files, again) {
		t.Fatalf("repeated build differed, error %v", err)
	}
	main, register := string(files[0].Data), string(files[1].Data)
	for _, want := range []string{"Verified.", "9007199254740993", "57.14%"} {
		if !strings.Contains(main, want) {
			t.Errorf("brief lacks %q in %s", want, main)
		}
	}
	method, result := strings.Index(register, "methods.txt"), strings.Index(register, "results.json")
	if method < 0 || result <= method {
		t.Errorf("register lost first-citation order: %s", register)
	}
	opts.OmitPaths = true
	hidden, err := Build(bundle, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range append(files, hidden...) {
		text := string(file.Data)
		for _, forbidden := range []string{"{{", "withheld-", "unused.txt", opts.Root} {
			if strings.Contains(text, forbidden) {
				t.Errorf("%s includes %q", file.Name, forbidden)
			}
		}
	}
	for _, file := range hidden {
		if bytes.Contains(file.Data, []byte("methods.txt")) || bytes.Contains(file.Data, []byte("results.json")) {
			t.Errorf("OmitPaths leaked source paths into %s", file.Name)
		}
	}
}

func TestBuildPacksWholeSectionsAndBoundsRegister(t *testing.T) {
	bundle, opts := briefFixture(t)
	opts.MaxBytes, opts.MaxSources = 8192, 1
	first, second := strings.Repeat("α", 3000), strings.Repeat("β", 3000)
	opts.Template = []byte("# First {{cite A}}\n" + first + "\n<!-- rkc:section -->\n# Second {{cite B}}\n" + second)
	files, err := Build(bundle, opts)
	if err != nil || len(files) != 4 {
		t.Fatalf("got %d files and error %v, want two sections and two register parts", len(files), err)
	}
	seen := map[string]bool{}
	for _, file := range files {
		if seen[file.Name] || filepath.Ext(file.Name) != ".md" || filepath.Base(file.Name) != file.Name {
			t.Errorf("unexpected output name %q", file.Name)
		}
		seen[file.Name] = true
		if len(file.Data) == 0 || len(file.Data) > opts.MaxBytes || !utf8.Valid(file.Data) {
			t.Errorf("%s has invalid data or size %d", file.Name, len(file.Data))
		}
	}
	for i, want := range []string{first, second, "results.json", "methods.txt"} {
		if !bytes.Contains(files[i].Data, []byte(want)) {
			t.Errorf("output %d omitted its section or receipt", i)
		}
	}
	opts.Template = []byte("# One section {{cite A}}\n" + first + second)
	if _, err := Build(bundle, opts); err == nil {
		t.Error("accepted one section exceeding the byte limit")
	}
}

func TestBuildRejectsInvalidDirectivesAndCredentials(t *testing.T) {
	bundle, opts := briefFixture(t)
	for _, tc := range []struct{ name, template string }{
		{"uncited", "Plain narrative"},
		{"unknown source", "{{cite Unknown}}"},
		{"unknown directive", "{{cite A}} {{invalid A}}"},
		{"missing number", "{{cite A}} {{num A /missing}}"},
		{"not numeric", "{{cite A}} {{num A /detail}}"},
		{"wrong count", "{{cite A}} {{check A /a 5}}"},
		{"wrong spelling", "{{cite A}} {{check A /a 4.0}}"},
		{"bad percentage", "{{cite A}} {{pct A /b /a 2}}"},
		{"bad precision", "{{cite A}} {{pct A /a /b bad}}"},
		{"line zero", "{{lines B 0 1}}"},
		{"reversed lines", "{{lines B 2 1}}"},
		{"line past end", "{{lines B 1 3}}"},
		{"credential", "{{cite A}}\ngh" + "p_" + strings.Repeat("Q", 32)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts.Template = []byte("# Report\n\n" + tc.template + "\n")
			if _, err := Build(bundle, opts); err == nil {
				t.Error("accepted invalid template")
			}
		})
	}
}

func TestBuildRechecksArtifactIdentity(t *testing.T) {
	for _, mode := range []string{"same size edit", "symlink", "missing", "excluded", "not in atlas"} {
		t.Run(mode, func(t *testing.T) {
			bundle, opts := briefFixture(t)
			path := filepath.Join(opts.Root, opts.Sources["A"])
			switch mode {
			case "same size edit":
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, bytes.Replace(body, []byte("4"), []byte("5"), 1), 0o600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Rename(path, path+".original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".original", path); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "excluded":
				bundle.Artifacts[0].Status = "excluded"
			case "not in atlas":
				bundle.Artifacts = bundle.Artifacts[1:]
			}
			if _, err := Build(bundle, opts); err == nil {
				t.Error("accepted unverified source")
			}
		})
	}
}

func TestCountAndNumberStayDistinct(t *testing.T) {
	b, opts := briefFixture(t)
	opts.Template = []byte("Count {{count A /a}}")
	if _, err := Build(b, opts); err == nil {
		t.Fatal("scalar accepted")
	}
	opts.Template = []byte("Number {{num A /a}} then count {{count A /a}}")
	if _, err := Build(b, opts); err == nil {
		t.Fatal("cached scalar accepted")
	}
	b.Artifacts[0] = func() rkcmodel.Artifact {
		a := b.Artifacts[0]
		raw := []byte(`{"a":[1,3,5]}`)
		writeErr := os.WriteFile(filepath.Join(opts.Root, a.Path), raw, 0600)
		if writeErr != nil {
			t.Fatal(writeErr)
		}
		a.SizeBytes = int64(len(raw))
		a.SHA256 = fmt.Sprintf("%x", sha256.Sum256(raw))
		a.LineCount = 1
		return a
	}()
	opts.Template = []byte("Count {{count A /a}}")
	parts, err := Build(b, opts)
	if err != nil || !strings.Contains(string(parts[0].Data), "Count 3") {
		t.Fatal("count failed", err)
	}
	opts.Template = []byte("Count {{count A /a}} then number {{num A /a}}")
	if _, err := Build(b, opts); err == nil {
		t.Fatal("cached length accepted as scalar")
	}
}
