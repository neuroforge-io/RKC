// Package secrets detects and redacts high-confidence credential material
// without retaining the credential value. It is deliberately conservative:
// findings are evidence for review, not proof that a credential is live.
package secrets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// Finding describes one heuristic match without retaining the matched value.
// Byte offsets are half-open, lines are one-based, columns are zero-based, and
// Fingerprint hashes only the finding kind and offsets within the supplied byte
// slice, not credential material.
type Finding struct {
	Kind        string  `json:"kind"`
	Confidence  float64 `json:"confidence"`
	StartByte   int     `json:"start_byte"`
	EndByte     int     `json:"end_byte"`
	StartLine   int     `json:"start_line"`
	StartColumn int     `json:"start_column"`
	EndLine     int     `json:"end_line"`
	EndColumn   int     `json:"end_column"`
	Fingerprint string  `json:"fingerprint"`
	KeyName     string  `json:"key_name,omitempty"`
}

type detector struct {
	kind       string
	confidence float64
	pattern    *regexp.Regexp
	group      int
}

var detectors = []detector{
	{kind: "private_key", confidence: 0.99, pattern: regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)},
	{kind: "aws_access_key", confidence: 0.98, pattern: regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`)},
	{kind: "github_token", confidence: 0.98, pattern: regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,255}\b`)},
	{kind: "github_fine_grained_token", confidence: 0.98, pattern: regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,255}\b`)},
	{kind: "slack_token", confidence: 0.97, pattern: regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,255}\b`)},
	{kind: "stripe_live_secret", confidence: 0.98, pattern: regexp.MustCompile(`\bsk_live_[A-Za-z0-9]{16,255}\b`)},
	{kind: "basic_auth_password", confidence: 0.9, pattern: regexp.MustCompile(`(?i)://[^\s/:@]{1,128}:([^\s/@]{8,256})@`), group: 1},
}

var assignmentPattern = regexp.MustCompile(`(?im)\b(password|passwd|secret|api[_-]?key|access[_-]?token|auth[_-]?token|private[_-]?key|client[_-]?secret)\b\s*[:=]\s*`)

// Quoted JSON keys need their own recognizer: the closing key quote prevents
// the ordinary assignment recognizer from matching. Preserve raw byte ranges,
// including escaped string bytes, so every export shares source citations.
var jsonStringFieldPattern = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"\s*:\s*"((?:[^"\\]|\\.)*)"`)

var sourceReferencePattern = regexp.MustCompile(`^(?:config|cfg|settings|env|self|this|process\.env)(?:\.[A-Za-z_][A-Za-z0-9_]*)+$`)

var placeholderValues = map[string]struct{}{
	"changeme": {}, "change-me": {}, "replace-me": {}, "replace_me": {}, "example": {},
	"example-value": {}, "dummy": {}, "placeholder": {}, "not-a-secret": {}, "your-secret-here": {},
	"development": {}, "password": {}, "secret": {}, "test-only": {}, "localhost": {},
}

// Scan returns deterministic, non-overlapping heuristic findings ordered by byte
// position. It suppresses recognized placeholders and references. Findings are
// review evidence, not proof that a credential is live, and an empty result is
// not proof that input contains no secret.
func Scan(data []byte) []Finding {
	findings, _ := ScanContext(context.Background(), data)
	return findings
}

// ScanContext provides cancellable scanning between detectors and findings.
// Regex evaluation itself is linear in the bounded input and is not interruptible.
// Line coordinates use one shared index instead of rescanning a large export
// from the beginning for every credential finding.
func ScanContext(ctx context.Context, data []byte) ([]Finding, error) {
	if ctx == nil {
		return nil, errors.New("secret scan context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var findings []Finding
	var lineOffsets []int
	makeIndexedFinding := func(start, end int, kind string, confidence float64, key string) Finding {
		if lineOffsets == nil {
			lineOffsets = []int{0}
			for index, value := range data {
				if value == '\n' {
					lineOffsets = append(lineOffsets, index+1)
				}
			}
		}
		startLine := sort.Search(len(lineOffsets), func(index int) bool { return lineOffsets[index] > start })
		endLine := sort.Search(len(lineOffsets), func(index int) bool { return lineOffsets[index] > end })
		return findingAt(start, end, startLine, start-lineOffsets[startLine-1], endLine, end-lineOffsets[endLine-1], kind, confidence, key)
	}
	for _, detector := range detectors {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		matches := detector.pattern.FindAllSubmatchIndex(data, -1)
		for _, match := range matches {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			start, end := match[0], match[1]
			if detector.group > 0 {
				position := detector.group * 2
				if position+1 >= len(match) || match[position] < 0 {
					continue
				}
				start, end = match[position], match[position+1]
			}
			value := data[start:end]
			if isPlaceholder(string(value)) {
				continue
			}
			findings = append(findings, makeIndexedFinding(start, end, detector.kind, detector.confidence, ""))
		}
	}
	consumed := 0
	for _, match := range assignmentPattern.FindAllSubmatchIndex(data, -1) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if match[0] < consumed {
			continue
		}
		start, end, value := assignmentValue(data, match[1])
		consumed = end
		if len(value) < minimumPropagatedLiteralBytes || isTypedParameterAnnotation(data, match[2], match[3], start) {
			continue
		}
		key := string(data[match[2]:match[3]])
		if isPlaceholder(value) || looksLikeReference(value) {
			continue
		}
		width, reference := assignmentEvidence(data, match[2], key, start, end, value)
		if reference {
			continue
		}
		findings = append(findings, makeIndexedFinding(start, end, "secret_assignment", assignmentConfidence(width), key))
	}
	for _, match := range jsonStringFieldPattern.FindAllSubmatchIndex(data, -1) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var key, value string
		if json.Unmarshal(data[match[2]-1:match[3]+1], &key) != nil {
			continue
		}
		qualifier, candidate := credentialKeyQualifier(key)
		if !candidate || json.Unmarshal(data[match[4]-1:match[5]+1], &value) != nil {
			continue
		}
		start, end, joined := assignmentValue(data, match[4]-1)
		if end > match[5] {
			value = joined
		}
		if value != "" && !isCredentialMetadata(qualifier, value) && !isPlaceholder(value) && !looksLikeReference(value) {
			confidence := 0.90
			// A conditional source descriptor is an expression, not a JSON
			// credential pair. Keep the literal fully masked and reviewable.
			if qualifier == "source" && end == match[5] && value == string(data[start:end]) &&
				token.IsIdentifier(value) && isCredentialMetadata("kind", value) && conditionalLabel(data[end+1:]) {
				confidence = assignmentConfidence(len(value))
			}
			findings = append(findings, makeIndexedFinding(start, end, "json_secret_field", confidence, key))
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return mergeFindings(findings), nil
}

func assignmentConfidence(width int) float64 {
	if width >= 20 {
		return 0.92
	}
	return 0.86
}

func conditionalLabel(tail []byte) bool {
	// Only a complete optional field with a simple condition and null alternative.
	tail = tail[:min(len(tail), 512)]
	end := bytes.IndexAny(tail, ",}\r\n")
	if end < 0 || tail[end] == '\r' || tail[end] == '\n' {
		return false
	}
	parts := strings.Fields(string(tail[:end]))
	return len(parts) == 4 && parts[0] == "if" && token.IsIdentifier(parts[1]) &&
		parts[2] == "else" && parts[3] == "None"
}

// Assignment boundaries come from the source, not from credential-shaped
// prefixes. Keep the original bytes (including escapes and joins) for masking.
func assignmentValue(data []byte, start int) (int, int, string) {
	if start >= len(data) {
		return start, start, ""
	}
	if data[start] == '(' && start+1 < len(data) && isQuote(data[start+1]) {
		start++
	}
	if !isQuote(data[start]) {
		end, depth := start, 0
		for end < len(data) && end-start < 512 {
			switch c := data[end]; {
			case c == '\n' || c == '\r' || c == '#' || c == ';':
				return start, end, string(data[start:end])
			case c == '(' || c == '[':
				depth++
			case c == ')' || c == ']':
				if depth == 0 {
					return start, end, string(data[start:end])
				}
				depth--
			case depth == 0 && (isQuote(c) || c == ' ' || c == '\t' || c == '\f' || c == ','):
				return start, end, string(data[start:end])
			case isQuote(c):
				end = quoteEnd(data, end)
				if end == len(data) || data[end] != c {
					return start, end, string(data[start:end])
				}
			}
			end++
		}
		return start, end, string(data[start:end])
	}
	open, end := start, start
	var joined strings.Builder
	for open < len(data) && isQuote(data[open]) {
		end = quoteEnd(data, open)
		joined.Write(data[open+1 : end])
		if end == len(data) || data[end] != data[open] {
			break
		}
		open = end + 1
		for open < len(data) && (data[open] == ' ' || data[open] == '\t') {
			open++
		}
		if open < len(data) && data[open] == '+' {
			open++
			for open < len(data) && strings.ContainsRune(" \t\r\n", rune(data[open])) {
				open++
			}
		}
	}
	return start + 1, end, joined.String()
}

func quoteEnd(data []byte, open int) int {
	end := open + 1
	for end < len(data) && data[end] != data[open] && data[end] != '\n' && data[end] != '\r' {
		if data[end] == '\\' && end+1 < len(data) {
			end++
		}
		end++
	}
	return end
}

func isQuote(c byte) bool { return c == '\'' || c == '"' }

// Only a complete unquoted call consisting of references supplies evidence
// for computed input. Incomplete syntax, string arguments and stand-alone
// dotted names are ambiguous and remain eligible for review.
func isReferenceCall(value string) bool {
	if len(value) > 512 || !strings.HasSuffix(value, ")") {
		return false
	}
	expr, err := parser.ParseExpr(value)
	if err != nil {
		return false
	}
	if _, ok := expr.(*ast.CallExpr); !ok {
		return false
	}
	reference := true
	ast.Inspect(expr, func(n ast.Node) bool {
		switch n.(type) {
		case nil, *ast.Ident, *ast.CallExpr, *ast.SelectorExpr, *ast.IndexExpr:
		default:
			reference = false
		}
		return reference
	})
	return reference
}

// A complete call with a single symbolic label is ambiguous. Score the literal
// without counting the callee's spelling, but retain the entire source span for
// review and masking. Only reference-only expressions can suppress a finding.
func assignmentEvidence(data []byte, keyStart int, key string, start, end int, value string) (width int, reference bool) {
	if start <= 0 || start > len(data) || isQuote(data[start-1]) {
		return len(value), false
	}
	if sourceReferencePattern.MatchString(strings.TrimRight(value, ")")) {
		return 0, true
	}
	tail := bytes.TrimLeft(data[end:], " \t\f")
	prefix := data[max(0, keyStart-512):keyStart]
	equals := bytes.Equal(bytes.TrimSpace(data[keyStart+len(key):start]), []byte("="))
	if equals && len(tail) > 0 && (tail[0] == ',' || tail[0] == ')') && token.IsIdentifier(value) &&
		(value == key || strings.HasSuffix(value, "_"+key)) && isCredentialMetadata("name", value) {
		// Forwarding a named argument requires call syntax. A bare assignment
		// or the same bytes inside quotes remain possible literal credentials.
		open := bytes.LastIndexByte(prefix, '(')
		if open > 0 && open > bytes.LastIndexByte(prefix, ')') {
			head := bytes.Fields(prefix[:open])
			args := bytes.TrimSpace(prefix[open+1:])
			if len(head) > 0 && (len(args) == 0 || args[len(args)-1] == ',') &&
				isReferenceCall(string(head[len(head)-1])+"()") {
				return 0, true
			}
		}
	}
	if len(value) > 512 || !strings.HasSuffix(value, ")") {
		return len(value), false
	}
	callee, args, ok := strings.Cut(value[:len(value)-1], "(")
	if ok && (len(tail) == 0 || strings.ContainsRune(",;#)]}\n\r", rune(tail[0]))) {
		arg := strings.TrimSpace(args)
		if equals && len(arg) == 3 && isQuote(arg[0]) && arg[2] == arg[0] &&
			(unicode.IsPunct(rune(arg[1])) || unicode.IsSymbol(rune(arg[1]))) &&
			unpackedSource(prefix, callee) {
			return 0, true
		}
		if len(arg) >= 2 && isQuote(arg[0]) && arg[len(arg)-1] == arg[0] {
			label := arg[1 : len(arg)-1]
			if token.IsIdentifier(label) && isCredentialMetadata("name", label) && isReferenceCall(callee+"()") {
				return len(label), false
			}
		}
	}
	return len(value), isReferenceCall(value)
}

// A sequence unpacked from a referenced value with a single punctuation
// separator contains no credential literal. Check both sides of the assignment.
func unpackedSource(prefix []byte, callee string) bool {
	line := strings.TrimSpace(string(prefix[bytes.LastIndexAny(prefix, "\r\n")+1:]))
	left, ok := strings.CutSuffix(line, ",")
	if !ok {
		return false
	}
	for _, name := range strings.Split(left, ",") {
		if !token.IsIdentifier(strings.TrimSpace(name)) {
			return false
		}
	}
	expr, err := parser.ParseExpr(callee)
	method, ok := expr.(*ast.SelectorExpr)
	if err != nil || !ok {
		return false
	}
	source := method.X
	if slice, ok := source.(*ast.SliceExpr); ok {
		for _, bound := range []ast.Expr{slice.Low, slice.High, slice.Max} {
			if bound != nil {
				if index, ok := bound.(*ast.BasicLit); !ok || index.Kind != token.INT {
					return false
				}
			}
		}
		source = slice.X
	}
	_, ok = source.(*ast.Ident)
	return ok
}

func isTypedParameterAnnotation(data []byte, keyStart, keyEnd, valueStart int) bool {
	if keyStart < 0 || keyEnd < keyStart || valueStart < keyEnd || valueStart > len(data) {
		return false
	}
	separator := strings.TrimSpace(string(data[keyEnd:valueStart]))
	if separator == "" || separator[0] != ':' {
		return false
	}

	// A name followed by a colon directly inside a declaration's parentheses is
	// a parameter type annotation in languages such as TypeScript. Real colon
	// assignments inside calls require an intervening object/map opener, while
	// equals assignments remain eligible for scanning.
	parentheses, brackets, braces := 0, 0, 0
	parameterOpen := -1

findParameterOpen:
	for index := keyStart - 1; index >= 0; index-- {
		switch data[index] {
		case ')':
			parentheses++
		case '(':
			if parentheses > 0 {
				parentheses--
			} else {
				parameterOpen = index
				break findParameterOpen
			}
		case ']':
			brackets++
		case '[':
			if brackets > 0 {
				brackets--
			} else {
				return false
			}
		case '}':
			braces++
		case '{':
			if braces > 0 {
				braces--
			} else {
				return false
			}
		}
	}
	if parameterOpen < 0 {
		return false
	}

	depth := 1
	parameterClose := -1

findParameterClose:
	for index := parameterOpen + 1; index < len(data); index++ {
		switch data[index] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				parameterClose = index
				break findParameterClose
			}
		}
	}
	if parameterClose < 0 {
		return false
	}
	suffixStart := parameterClose + 1
	for suffixStart < len(data) {
		switch data[suffixStart] {
		case ' ', '\t', '\r', '\n':
			suffixStart++
			continue
		}
		break
	}
	if suffixStart >= len(data) {
		return false
	}
	switch data[suffixStart] {
	case ':', '{', ';':
		return true
	case '=', '-':
		return suffixStart+1 < len(data) && data[suffixStart+1] == '>'
	}
	return false
}

// IsSecretName reports whether a case-insensitive name, after treating dots and
// hyphens as underscores, contains a credential-related marker. It is a naming
// heuristic and does not inspect a value.
func IsSecretName(name string) bool {
	name = strings.ToUpper(strings.ReplaceAll(strings.ReplaceAll(name, "-", "_"), ".", "_"))
	for _, marker := range []string{"PASSWORD", "PASSWD", "SECRET", "TOKEN", "API_KEY", "PRIVATE_KEY", "CREDENTIAL", "CLIENT_SECRET"} {
		if strings.Contains(name, marker) {
			return true
		}
	}
	return false
}

// IsPlaceholder reports whether value matches the scanner's suppression
// heuristic for examples, templates, replacement markers, or repeated dummy
// bytes. A true result is not an authorization to publish the value.
func IsPlaceholder(value string) bool { return isPlaceholder(value) }

// Redact returns a byte-for-byte-length copy with each valid finding range
// replaced by asterisks except for CR, LF, and tab bytes, which preserve source
// layout. It merges overlaps, clamps out-of-range offsets, and never mutates data.
func Redact(data []byte, findings []Finding) []byte {
	output, _ := RedactContext(context.Background(), data, findings)
	return output
}

// RedactContext returns no partially redacted output when cancelled.
func RedactContext(ctx context.Context, data []byte, findings []Finding) ([]byte, error) {
	if ctx == nil {
		return nil, errors.New("secret redaction context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	output := append([]byte(nil), data...)
	for _, finding := range mergeFindings(append([]Finding(nil), findings...)) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		start, end := finding.StartByte, finding.EndByte
		if start < 0 {
			start = 0
		}
		if end > len(output) {
			end = len(output)
		}
		if start >= end {
			continue
		}
		for index := start; index < end; index++ {
			if index%65536 == 0 && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			switch output[index] {
			case '\n', '\r', '\t':
				// Preserve exact line and byte layout for provenance.
			default:
				output[index] = '*'
			}
		}
	}
	return output, ctx.Err()
}

func makeFinding(data []byte, start, end int, kind string, confidence float64, key string) Finding {
	startLine, startColumn := lineColumn(data, start)
	endLine, endColumn := lineColumn(data, end)
	return findingAt(start, end, startLine, startColumn, endLine, endColumn, kind, confidence, key)
}

func findingAt(start, end, startLine, startColumn, endLine, endColumn int, kind string, confidence float64, key string) Finding {
	// Fingerprints identify a finding location; they deliberately do not hash
	// the credential value, which would permit offline confirmation of
	// low-entropy passwords from public output.
	digest := sha256.Sum256([]byte(kind + ":" + strconv.Itoa(start) + ":" + strconv.Itoa(end)))
	return Finding{Kind: kind, Confidence: confidence, StartByte: start, EndByte: end, StartLine: startLine, StartColumn: startColumn, EndLine: endLine, EndColumn: endColumn, Fingerprint: hex.EncodeToString(digest[:8]), KeyName: key}
}

func lineColumn(data []byte, offset int) (line, column int) {
	line = 1
	if offset > len(data) {
		offset = len(data)
	}
	for index := 0; index < offset; index++ {
		if data[index] == '\n' {
			line++
			column = 0
		} else {
			column++
		}
	}
	return line, column
}

func mergeFindings(findings []Finding) []Finding {
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].StartByte != findings[j].StartByte {
			return findings[i].StartByte < findings[j].StartByte
		}
		if findings[i].EndByte != findings[j].EndByte {
			return findings[i].EndByte > findings[j].EndByte
		}
		return findings[i].Kind < findings[j].Kind
	})
	output := make([]Finding, 0, len(findings))
	for _, finding := range findings {
		if finding.EndByte <= finding.StartByte {
			continue
		}
		if len(output) == 0 || finding.StartByte >= output[len(output)-1].EndByte {
			output = append(output, finding)
			continue
		}
		previous := &output[len(output)-1]
		if finding.Confidence > previous.Confidence {
			previous.Kind = finding.Kind
			previous.Confidence = finding.Confidence
			previous.Fingerprint = finding.Fingerprint
			previous.KeyName = finding.KeyName
		}
		if finding.EndByte > previous.EndByte {
			previous.EndByte = finding.EndByte
			previous.EndLine = finding.EndLine
			previous.EndColumn = finding.EndColumn
		}
	}
	return output
}

func isPlaceholder(value string) bool {
	// Rescanning a sanitized bundle must recognize only our exact marker.
	// Check before trimming or folding so decorated values still get reviewed.
	if value == redactionToken {
		return true
	}
	value = strings.TrimSpace(strings.Trim(value, "'\"`"))
	lower := strings.ToLower(value)
	if _, ok := placeholderValues[lower]; ok {
		return true
	}
	if value == "" || strings.HasPrefix(value, "${") || strings.HasPrefix(value, "{{") || strings.HasPrefix(value, "<") || strings.HasPrefix(lower, "example-") || strings.HasPrefix(lower, "dummy-") || strings.Contains(lower, "replace") {
		return true
	}
	allSame := true
	for index := 1; index < len(value); index++ {
		if value[index] != value[0] {
			allSame = false
			break
		}
	}
	return allSame && len(value) >= 8
}

func looksLikeReference(value string) bool {
	return strings.HasPrefix(value, "env:") || strings.HasPrefix(value, "secret://") || strings.HasPrefix(value, "vault:") || strings.HasPrefix(value, "file:")
}
