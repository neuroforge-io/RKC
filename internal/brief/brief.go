// Package brief compiles operator-authored Markdown against selected atlas
// artifacts. It never evaluates template code or copies raw source bodies.
package brief

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/neuroforge-io/RKC/internal/security/secrets"
	"github.com/neuroforge-io/RKC/internal/sourcepath"
	"github.com/neuroforge-io/RKC/pkg/rkcmodel"
)

const (
	MaxTemplate   = 4_000_000
	maxArtifact   = 16 << 20
	maxWorkingSet = 96 << 20
	maxRequests   = 4096
	sectionBreak  = "<!-- rkc:section -->"
)

type Options struct {
	Root                 string
	Sources              map[string]string
	Template             []byte
	MaxBytes, MaxSources int
	OmitPaths            bool
	Prefix               string
}

type File struct {
	Name string
	Data []byte
}

type record struct {
	artifact rkcmodel.Artifact
	data     []byte
	values   map[string]string
	fields   []string
}

type compiler struct {
	opts                 Options
	inventory            map[string]rkcmodel.Artifact
	records              map[string]*record
	refs                 []string
	size, work, requests int
}

var label = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// Build validates all references and size limits before returning any files.
func Build(bundle rkcmodel.Bundle, opts Options) ([]File, error) {
	if opts.MaxBytes == 0 {
		opts.MaxBytes = 4_000_000
	}
	if opts.MaxSources == 0 {
		opts.MaxSources = 100
	}
	if opts.Prefix == "" {
		opts.Prefix = "Brief"
	}
	if opts.MaxBytes < 1 || opts.MaxBytes > maxWorkingSet || opts.MaxSources < 1 ||
		!label.MatchString(opts.Prefix) {
		return nil, errors.New("invalid brief limits or filename prefix")
	}
	if len(opts.Template) == 0 || len(opts.Template) > MaxTemplate || !utf8.Valid(opts.Template) ||
		bytes.IndexByte(opts.Template, 0) >= 0 || len(secrets.Scan(opts.Template)) > 0 {
		return nil, errors.New("brief requires a bounded UTF-8 template without probable credentials")
	}
	c := compiler{opts: opts, inventory: map[string]rkcmodel.Artifact{}, records: map[string]*record{}}
	for _, a := range bundle.Artifacts {
		if _, exists := c.inventory[a.Path]; exists {
			return nil, errors.New("ambiguous artifact path")
		}
		c.inventory[a.Path] = a
	}
	var sections []string
	for i, s := range strings.Split(string(opts.Template), sectionBreak) {
		rendered, err := c.render(s)
		if err != nil {
			return nil, fmt.Errorf("section %d: %w", i+1, err)
		}
		if text := strings.TrimSpace(rendered); text != "" {
			sections = append(sections, text+"\n\n")
		}
	}
	if len(c.refs) == 0 || len(sections) == 0 {
		return nil, errors.New("brief needs text and at least one source")
	}
	body, err := pack(sections, "", opts.Prefix, opts.MaxBytes, len(sections))
	if err != nil {
		return nil, err
	}
	entries := make([]string, 0, len(c.records))
	for _, id := range citationOrder(c.refs) {
		r := c.records[id]
		var b strings.Builder
		fmt.Fprintf(&b, "## %s\n\n", id)
		if !opts.OmitPaths {
			fmt.Fprintf(&b, "Source %s\n\n", inline(r.artifact.Path))
		}
		if len(r.fields) > 0 {
			fmt.Fprintf(&b, "Checked %s\n\n", strings.Join(citationOrder(r.fields), ", "))
		}
		fmt.Fprintf(&b, "SHA-256 %s\n\n", inline(r.artifact.SHA256))
		entries = append(entries, b.String())
	}
	header := "# Evidence register\n\nRKC snapshot " + inline(bundle.Snapshot.ID) + "\n\nRKC checked the fields and line ranges listed here against each selected file. The author supplied the narrative and other calculations. A digest identifies the file used. It does not certify the underlying result.\n\n"
	index, err := pack(entries, header, opts.Prefix+"-Sources", opts.MaxBytes, opts.MaxSources)
	if err != nil {
		return nil, err
	}
	files := append(body, index...)
	for _, f := range files {
		if len(secrets.Scan(f.Data)) > 0 {
			return nil, fmt.Errorf("probable credential in %s", f.Name)
		}
	}
	return files, nil
}

func inline(s string) string {
	// Keep untrusted paths and field names on one line, inside one code span.
	return "`" + strings.NewReplacer("`", "%60", "\n", "%0A", "\r", "%0D").Replace(s) + "`"
}

func (c *compiler) load(id string) (*record, error) {
	if r := c.records[id]; r != nil {
		return r, nil
	}
	path, ok := c.opts.Sources[id]
	a, found := c.inventory[path]
	switch a.Status {
	case "text", "parsed", "syntax_parsed", "semantic_parsed":
	default:
		return nil, errors.New("missing or excluded source")
	}
	if !label.MatchString(id) || !ok || !found || !a.Text || a.SHA256 == "" || a.SizeBytes < 0 || a.SizeBytes > maxArtifact {
		return nil, errors.New("source is not an admitted text artifact")
	}
	if c.size+int(a.SizeBytes) > maxWorkingSet {
		return nil, errors.New("brief source budget exceeded")
	}
	f, err := sourcepath.OpenRegular(c.opts.Root, path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, a.SizeBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != a.SizeBytes || fmt.Sprintf("%x", sha256.Sum256(data)) != a.SHA256 || !utf8.Valid(data) {
		return nil, fmt.Errorf("source %s changed since compilation", id)
	}
	r := &record{artifact: a, data: data, values: map[string]string{}}
	c.records[id] = r
	c.size += len(data)
	return r, nil
}

func (c *compiler) render(s string) (string, error) {
	var b strings.Builder
	for {
		before, tail, ok := strings.Cut(s, "{{")
		if strings.Contains(before, "}}") {
			return "", errors.New("unmatched closing delimiter")
		}
		b.WriteString(before)
		if !ok {
			break
		}
		directive, rest, closed := strings.Cut(tail, "}}")
		c.requests++
		if !closed || len(directive) > 1024 || strings.Contains(directive, "{{") || c.requests > maxRequests {
			return "", errors.New("invalid directive or too many requests")
		}
		val, err := c.expand(strings.Fields(directive))
		if err != nil {
			return "", fmt.Errorf("directive %d: %w", c.requests, err)
		}
		b.WriteString(val)
		s = rest
	}
	return b.String(), nil
}

func (c *compiler) expand(args []string) (string, error) {
	arity := map[string]int{"cite": 2, "lines": 4, "num": 3, "count": 3, "pct": 5, "check": 4}
	if len(args) < 2 || arity[args[0]] != len(args) {
		return "", errors.New("unknown directive or incorrect arguments")
	}
	id := args[1]
	r, err := c.load(id)
	if err != nil {
		return "", err
	}
	c.refs = append(c.refs, id)
	switch args[0] {
	case "cite":
		return "[" + id + "]", nil
	case "lines":
		first, e1 := strconv.Atoi(args[2])
		last, e2 := strconv.Atoi(args[3])
		if e1 != nil || e2 != nil || first < 1 || last < first || last > r.artifact.LineCount {
			return "", errors.New("invalid source line range")
		}
		span := fmt.Sprintf("L%d–%d", first, last)
		r.fields = append(r.fields, span)
		return "[" + id + " " + span + "]", nil
	}
	read := func(pointer string) (string, error) {
		key, extract := pointer, Metric
		if args[0] == "count" {
			key, extract = "count "+pointer, Count
		}
		if value, ok := r.values[key]; ok {
			return value, nil
		}
		c.work += len(r.data)
		if c.work > 512<<20 {
			return "", errors.New("metric scan budget exceeded")
		}
		v, err := extract(r.data, pointer)
		if err != nil {
			return "", fmt.Errorf("metric in %s: %w", id, err)
		}
		if len(v) > 1024 {
			return "", errors.New("oversized metric")
		}
		r.values[key] = v
		r.fields = append(r.fields, inline(key)+" = "+v)
		return v, nil
	}
	n, err := read(args[2])
	if err != nil {
		return "", err
	}
	switch args[0] {
	case "num", "count":
		return n, nil
	case "check":
		if args[3] != n {
			return "", fmt.Errorf("numeric assertion failed for %s", id)
		}
		return "", nil
	}
	total, err := read(args[3])
	if err != nil {
		return "", err
	}
	decimals, err := strconv.Atoi(args[4])
	if err != nil {
		return "", errors.New("invalid percentage precision")
	}
	return Percent(n, total, decimals)
}
