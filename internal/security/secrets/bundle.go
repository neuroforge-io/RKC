package secrets

import (
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/neuroforge-io/RKC/pkg/rkcmodel"
)

const redactionToken = "[REDACTED]"

// Short credential literals such as "one" and "two" can also occur inside
// unrelated paths, identifiers, and prose. Preserve the former assignment
// detector's eight-byte floor for cross-field substring propagation; short
// values remain redacted in their source spans and named credential fields.
const minimumPropagatedLiteralBytes = 8

// SensitiveLiterals returns the exact source substrings identified by Scan.
// Callers must keep the result in memory only; it exists solely to remove the
// same values from parser/plugin records before they enter the canonical graph.
func SensitiveLiterals(data []byte, findings []Finding) []string {
	seen := map[string]struct{}{}
	for _, finding := range findings {
		start, end := finding.StartByte, finding.EndByte
		if start < 0 || end > len(data) || start >= end {
			continue
		}
		value := string(data[start:end])
		if strings.TrimSpace(value) != "" {
			seen[value] = struct{}{}
		}
	}
	values := make([]string, 0, len(seen))
	for value := range seen {
		values = append(values, value)
	}
	sort.Slice(values, func(i, j int) bool {
		if len(values[i]) == len(values[j]) {
			return values[i] < values[j]
		}
		return len(values[i]) > len(values[j])
	})
	return values
}

// SanitizeBundle masks detected source patterns and credential-like map fields.
// Transient literals of at least eight bytes also propagate across canonical
// payload strings. Valid typed digests and fixed vocabularies retain their
// structural meaning; generic maps are always treated as payload. Short source
// literals never rewrite unrelated identities or prose. This runs before
// validation, search indexing, or any export.
func SanitizeBundle(bundle *rkcmodel.Bundle, literals []string) int {
	return sanitizeBundle(bundle, literals, nil)
}

// SanitizeBundleWithInventory requires an unambiguous binding to the original
// scanner observation before preserving an artifact digest during plugin merge.
func SanitizeBundleWithInventory(bundle *rkcmodel.Bundle, literals []string, inventory []rkcmodel.Artifact) int {
	if bundle == nil {
		return 0
	}
	return sanitizeBundle(bundle, literals, protectedCanonicalStrings(bundle, inventory))
}

func sanitizeBundle(bundle *rkcmodel.Bundle, literals []string, protected map[*string]struct{}) int {
	if bundle == nil {
		return 0
	}
	clean := make([]string, 0, len(literals))
	seen := map[string]struct{}{}
	for _, literal := range literals {
		if len(literal) < minimumPropagatedLiteralBytes {
			continue
		}
		if _, ok := seen[literal]; ok {
			continue
		}
		seen[literal] = struct{}{}
		clean = append(clean, literal)
	}
	sort.Slice(clean, func(i, j int) bool {
		if len(clean[i]) == len(clean[j]) {
			return clean[i] < clean[j]
		}
		return len(clean[i]) > len(clean[j])
	})
	redactions := 0
	redactValue(reflect.ValueOf(bundle), clean, &redactions, true, protected)
	return redactions
}

// protectedCanonicalStrings marks only exactly
// inventory-bound artifact digests. Pointer identity keeps an equal credential
// value in an attribute or document fully subject to normal redaction.
func protectedCanonicalStrings(bundle *rkcmodel.Bundle, inventory []rkcmodel.Artifact) map[*string]struct{} {
	protected := make(map[*string]struct{})
	observed := make(map[string]rkcmodel.Artifact, len(inventory))
	ambiguous := make(map[string]bool)
	for _, artifact := range inventory {
		if artifact.ID == "" || ambiguous[artifact.ID] {
			continue
		}
		if _, duplicate := observed[artifact.ID]; duplicate {
			delete(observed, artifact.ID)
			ambiguous[artifact.ID] = true
			continue
		}
		observed[artifact.ID] = artifact
	}
	occurrences := make(map[string]int, len(bundle.Artifacts))
	for _, artifact := range bundle.Artifacts {
		occurrences[artifact.ID]++
	}
	for i := range bundle.Artifacts {
		artifact := &bundle.Artifacts[i]
		source, ok := observed[artifact.ID]
		if !ok || occurrences[artifact.ID] != 1 ||
			artifact.Path == "" || artifact.Path != source.Path ||
			artifact.Kind != source.Kind || !rkcmodel.IsKnownArtifactKind(artifact.Kind) ||
			artifact.SizeBytes < 0 || artifact.SizeBytes != source.SizeBytes ||
			artifact.SHA256 != source.SHA256 ||
			len(artifact.SHA256) != 64 ||
			strings.Trim(artifact.SHA256, "0123456789abcdef") != "" {
			continue
		}
		protected[&artifact.SHA256] = struct{}{}
		if artifact.ContentID == "sha256:"+artifact.SHA256 {
			protected[&artifact.ContentID] = struct{}{}
		}
	}
	return protected
}

func redactReflect(value reflect.Value, literals []string, redactions *int) {
	redactValue(value, literals, redactions, true, nil)
}

func redactValue(value reflect.Value, literals []string, redactions *int, structural bool, protected map[*string]struct{}) {
	if !value.IsValid() {
		return
	}
	switch value.Kind() {
	case reflect.Pointer:
		if !value.IsNil() {
			redactValue(value.Elem(), literals, redactions, structural, protected)
		}
	case reflect.Interface:
		if value.IsNil() {
			return
		}
		copyValue := reflect.New(value.Elem().Type()).Elem()
		copyValue.Set(value.Elem())
		redactValue(copyValue, literals, redactions, false, nil)
		if value.CanSet() {
			value.Set(copyValue)
		}
	case reflect.Struct:
		owner := value.Type()
		for index := 0; index < value.NumField(); index++ {
			field := value.Field(index)
			if field.CanSet() {
				if structural && field.Kind() == reflect.String &&
					preserveStructuralString(owner, owner.Field(index).Name, field.String()) {
					if protected != nil && owner == artifactStruct && (owner.Field(index).Name == "SHA256" || owner.Field(index).Name == "ContentID") {
						if _, bound := protected[field.Addr().Interface().(*string)]; !bound {
							redactValue(field, literals, redactions, false, nil)
						}
					}
					continue
				}
				redactValue(field, literals, redactions, structural, protected)
			}
		}
	case reflect.Slice:
		if value.Type().Elem().Kind() == reflect.Uint8 {
			return
		}
		for index := 0; index < value.Len(); index++ {
			redactValue(value.Index(index), literals, redactions, structural, protected)
		}
	case reflect.Array:
		for index := 0; index < value.Len(); index++ {
			redactValue(value.Index(index), literals, redactions, structural, protected)
		}
	case reflect.Map:
		if value.IsNil() {
			return
		}
		entries := sanitizedMapEntries(value, literals)
		rebuilt := reflect.MakeMapWithSize(value.Type(), len(entries))
		for _, entry := range entries {
			*redactions += entry.keyRedactions
			current := value.MapIndex(entry.originalKey)
			copyValue := reflect.New(current.Type()).Elem()
			copyValue.Set(current)
			if name, ok := mapKeyString(entry.originalKey); ok && !entry.keyChanged {
				if qualifier, found := credentialKeyQualifier(name); found {
					redactCredentialMapString(copyValue, qualifier, redactions)
				}
			}
			// Attributes and other open maps are payload, including any typed
			// structs nested inside them. Their keys cannot confer provenance.
			redactValue(copyValue, literals, redactions, false, nil)
			key := uniqueMapKey(rebuilt, entry.sanitizedKey)
			rebuilt.SetMapIndex(key, copyValue)
		}
		if value.CanSet() {
			value.Set(rebuilt)
		} else {
			// A directly supplied map value is mutable even though the reflect
			// value itself is not settable. Replace its entries only after the
			// complete sanitized map has been assembled.
			for _, key := range value.MapKeys() {
				value.SetMapIndex(key, reflect.Value{})
			}
			for _, key := range rebuilt.MapKeys() {
				value.SetMapIndex(key, rebuilt.MapIndex(key))
			}
		}
	case reflect.String:
		if !value.CanSet() {
			return
		}
		text, count := sanitizeText(value.String(), literals)
		*redactions += count
		value.SetString(text)
	}
}

var credentialKeySeparators = strings.NewReplacer("-", "", ".", "", "_", "")

// Keep the qualifier after the credential marker. Provider prefixes, deployment
// names, backup slots and unknown suffixes can all carry credential values.
func credentialKeyQualifier(name string) (string, bool) {
	compact := strings.ToLower(credentialKeySeparators.Replace(name))
	for _, marker := range []string{"password", "passwd", "apikey", "privatekey", "secret", "credential", "token"} {
		for rest := compact; ; {
			_, tail, found := strings.Cut(rest, marker)
			if !found {
				break
			}
			// A tokenizer or tokenization method is a linguistic operation.
			// Keep checking for another marker in the same field name.
			if marker == "token" && (strings.HasPrefix(tail, "ize") || strings.HasPrefix(tail, "ization") || strings.HasPrefix(tail, "izing")) {
				rest = tail
				continue
			}
			if marker == "token" && tail == "s" {
				return "count", true
			}
			return tail, true
		}
	}
	return "", false
}

// A qualifier alone does not establish metadata. Require evidence of the
// declared value type before preserving counters or symbolic descriptors.
func isCredentialMetadata(qualifier, value string) bool {
	switch qualifier {
	case "count", "limit", "budget", "size":
		_, err := strconv.ParseUint(value, 10, 64)
		return err == nil
	case "env", "kind", "name", "policy", "status", "type":
		for _, c := range value {
			if c != '-' && c != '_' && c != '.' && !(c >= 'a' && c <= 'z') && !(c >= 'A' && c <= 'Z') {
				return false
			}
		}
		return value != "" && (value == strings.ToLower(value) || value == strings.ToUpper(value))
	}
	return false
}

// Bare plugin attributes no longer have their original source syntax. Their
// credential-like key supplies the missing context, without turning that value
// into a substring replacement rule for every other field in the repository.
func redactCredentialMapString(value reflect.Value, qualifier string, redactions *int) {
	if value.Kind() == reflect.Pointer {
		if !value.IsNil() {
			redactCredentialMapString(value.Elem(), qualifier, redactions)
		}
		return
	}

	if value.Kind() == reflect.Interface && !value.IsNil() {
		copyValue := reflect.New(value.Elem().Type()).Elem()
		copyValue.Set(value.Elem())
		redactCredentialMapString(copyValue, qualifier, redactions)
		if value.CanSet() {
			value.Set(copyValue)
		}
		return
	}
	if value.Kind() != reflect.String || !value.CanSet() {
		return
	}
	text := value.String()
	if text == "" || text == redactionToken || isCredentialMetadata(qualifier, text) || isPlaceholder(text) || looksLikeReference(text) {
		return
	}
	value.SetString(redactionToken)
	*redactions++
}

type sanitizedMapEntry struct {
	originalKey   reflect.Value
	sanitizedKey  reflect.Value
	keyChanged    bool
	keyRedactions int
}

func sanitizedMapEntries(value reflect.Value, literals []string) []sanitizedMapEntry {
	keys := value.MapKeys()
	entries := make([]sanitizedMapEntry, 0, len(keys))
	for _, key := range keys {
		entry := sanitizedMapEntry{originalKey: key, sanitizedKey: key}
		if original, ok := mapKeyString(key); ok {
			text, count := sanitizeText(original, literals)
			entry.keyRedactions = count
			entry.keyChanged = text != original
			if entry.keyChanged {
				entry.sanitizedKey = mapKeyWithString(key, text)
			}
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool {
		// Preserve legitimate, already-safe keys when a redacted key would
		// otherwise collide with one. Changed keys are then assigned stable
		// suffixes in lexical source-key order.
		if entries[i].keyChanged != entries[j].keyChanged {
			return !entries[i].keyChanged
		}
		left, leftString := mapKeyString(entries[i].originalKey)
		right, rightString := mapKeyString(entries[j].originalKey)
		if leftString != rightString {
			return leftString
		}
		if left != right {
			return left < right
		}
		return entries[i].originalKey.Type().String() < entries[j].originalKey.Type().String()
	})
	return entries
}

func uniqueMapKey(target reflect.Value, candidate reflect.Value) reflect.Value {
	base, stringKey := mapKeyString(candidate)
	if !target.MapIndex(candidate).IsValid() || !stringKey {
		return candidate
	}
	for ordinal := 2; ; ordinal++ {
		key := mapKeyWithString(candidate, base+"#"+strconv.Itoa(ordinal))
		if !target.MapIndex(key).IsValid() {
			return key
		}
	}
}

func mapKeyString(key reflect.Value) (string, bool) {
	current := key
	for current.IsValid() && current.Kind() == reflect.Interface {
		if current.IsNil() {
			return "", false
		}
		current = current.Elem()
	}
	if !current.IsValid() || current.Kind() != reflect.String {
		return "", false
	}
	return current.String(), true
}

func mapKeyWithString(key reflect.Value, text string) reflect.Value {
	if key.Kind() == reflect.String {
		updated := reflect.New(key.Type()).Elem()
		updated.SetString(text)
		return updated
	}
	concrete := key.Elem()
	updatedConcrete := reflect.New(concrete.Type()).Elem()
	updatedConcrete.SetString(text)
	updated := reflect.New(key.Type()).Elem()
	updated.Set(updatedConcrete)
	return updated
}

func sanitizeText(text string, literals []string) (string, int) {
	redactions := 0
	if findings := Scan([]byte(text)); len(findings) > 0 {
		text = string(Redact([]byte(text), findings))
		redactions += len(findings)
	}
	for _, literal := range literals {
		count := strings.Count(text, literal)
		if count == 0 {
			continue
		}
		text = strings.ReplaceAll(text, literal, redactionToken)
		redactions += count
	}
	return text, redactions
}
