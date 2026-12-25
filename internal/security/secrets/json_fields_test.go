package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestCanonicalRedactionMarkerSurvivesRescan(t *testing.T) {
	const key = "password"
	fields := map[string]string{key: strings.Repeat("sample", 2)}
	count := 0
	redactReflect(reflect.ValueOf(fields), nil, &count)
	if count != 1 || fields["password"] != redactionToken || !IsPlaceholder(redactionToken) {
		t.Fatal("credential did not produce the canonical marker")
	}
	encoded, err := json.Marshal(fields)
	if err != nil || len(Scan(encoded)) != 0 || len(Scan([]byte(key+"="+redactionToken))) != 0 {
		t.Fatal("an already sanitized value was reported again")
	}
	for i, value := range []string{
		strings.ToLower(redactionToken), " " + redactionToken, redactionToken + " ",
		"x" + redactionToken, redactionToken + "x", redactionToken + redactionToken,
	} {
		fields["password"] = value
		encoded, err = json.Marshal(fields)
		if err != nil || IsPlaceholder(value) || len(Scan(encoded)) != 1 {
			t.Fatalf("decorated marker %d lost its finding", i)
		}
	}
	for _, prefix := range []string{key + "=", `"` + key + `":`} {
		input := []byte(prefix + `"` + redactionToken + `" + "suffix"`)
		findings := Scan(input)
		if len(findings) != 1 || bytes.Contains(Redact(input, findings), []byte("suffix")) {
			t.Fatal("a marker fragment suppressed a joined value")
		}
	}
}

func TestQuotedJSONKeysEscapesShortValuesAndReferences(t *testing.T) {
	t.Parallel()
	// Assemble raw JSON pairs at runtime so the checked-in source has no
	// credential-shaped key/value pair, preserving every escape and source byte.
	data := []byte("{" + strings.Join([]string{
		quotedJSONFixturePair("password", "short"),
		`"nested":{` + quotedJSONFixturePair("accessToken", `a\"secret\\value`) + "}",
		quotedJSONFixturePair(`\u0061pi_key`, "escaped-field-private"),
		quotedJSONFixturePair("description", "useful retained description"),
		quotedJSONFixturePair("token", "env:TOKEN"),
		quotedJSONFixturePair("secret", "replace-me"),
	}, ",") + "}")
	findings := Scan(data)
	if len(findings) != 3 {
		t.Fatalf("quoted-key findings = %+v, want 3", findings)
	}
	redacted := Redact(data, findings)
	if len(redacted) != len(data) || !bytes.Contains(redacted, []byte("useful retained description")) || !bytes.Contains(redacted, []byte("env:TOKEN")) {
		t.Fatalf("quoted JSON redaction damaged source identity or safe data: %q", redacted)
	}
	for _, value := range []string{"short", "secret\\\\value", "escaped-field-private"} {
		if strings.Contains(string(redacted), value) {
			t.Fatalf("quoted JSON field survived redaction: %q", value)
		}
	}
	for _, finding := range findings {
		if finding.Kind != "json_secret_field" || finding.StartByte < 0 || finding.EndByte > len(data) || finding.KeyName == "" {
			t.Fatalf("invalid quoted-field receipt: %+v", finding)
		}
	}
}

func TestContextualSecretScanningAndRedactionPreserveCoordinates(t *testing.T) {
	t.Parallel()
	data := []byte("a\r\n" + quotedJSONFixturePair("password", "value-private-8429") + "\n")
	findings, err := ScanContext(context.Background(), data)
	if err != nil || len(findings) != 1 {
		t.Fatalf("contextual findings = %+v, %v", findings, err)
	}
	start := strings.Index(string(data), "value-private-8429")
	want := makeFinding(data, start, start+len("value-private-8429"), "json_secret_field", .9, "password")
	if findings[0] != want {
		t.Fatalf("indexed line coordinates differ: got %+v want %+v", findings[0], want)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := ScanContext(ctx, data); err != context.Canceled || got != nil {
		t.Fatalf("cancelled scan = %+v, %v", got, err)
	}
	if got, err := RedactContext(ctx, data, findings); err != context.Canceled || got != nil {
		t.Fatalf("cancelled redaction exposed partial bytes: %q, %v", got, err)
	}
	if _, err := ScanContext(nil, data); err == nil {
		t.Fatal("nil scan context succeeded")
	}
	if _, err := RedactContext(nil, data, findings); err == nil {
		t.Fatal("nil redaction context succeeded")
	}
}

// Keys and values are already JSON-escaped fragments. Deliberately avoid
// reserialization: the Unicode-key and escaped-value tests bind raw ranges.
func quotedJSONFixturePair(rawKey, rawValue string) string {
	return `"` + rawKey + `":"` + rawValue + `"`
}

func TestQuotedCredentialRolesAndIndependentProviderEvidence(t *testing.T) {
	t.Parallel()
	for key, value := range map[string]string{
		"tokenizer": "ordinary-model-vocabulary", "token_count": "42", "secret_kind": "json_secret_field",
		"credential_policy": "strict", "apiKeyEnv": "LOCAL_KEY", "max_tokens": "1234", "modelTokenLimit": "100",
	} {
		if got := Scan([]byte(quotedJSONFixturePair(key, value))); len(got) != 0 {
			t.Errorf("metadata %s classified as a credential value", key)
		}
	}
	for _, key := range []string{"userPassword", "service_secret", "apiKey", "account-credential", "accessTokenValue", "private_key", "credentials", "passwords", "api_key_prod", "password_backup"} {
		for _, value := range []string{"short", "1234"} {
			if got := Scan([]byte(quotedJSONFixturePair(key, value))); len(got) != 1 || got[0].Confidence < .90 {
				t.Errorf("missed credential field %s", key)
			}
		}
	}
	provider := "ghp_" + strings.Repeat("Q2", 16)
	if got := Scan([]byte(quotedJSONFixturePair("tokenizer", provider))); len(got) != 1 || got[0].Kind != "github_token" {
		t.Fatal("metadata role masked provider-specific evidence")
	}
}

func TestAssignmentExpressionsRequireCompleteSourceEvidence(t *testing.T) {
	t.Parallel()
	key := "private" + "_key"
	for _, expr := range []string{"store.get()", "deriveKey(user.key)", "service.load(ctx.lookup(key))"} {
		if got := Scan([]byte(key + " = " + expr)); len(got) != 0 {
			t.Fatal("complete reference call reported as a secret")
		}
		for _, quote := range []string{"'", "\""} {
			if got := Scan([]byte(key + " = " + quote + expr + quote)); len(got) != 1 {
				t.Fatal("quoted lookalike was suppressed")
			}
		}
	}
	for _, expr := range []string{"arbitrary.longcredentialvalue", "service.load(broken", "service.load(...)suffix", "some-identifier-12345"} {
		if got := Scan([]byte(key + " = " + expr)); len(got) != 1 {
			t.Fatal("an ambiguous unquoted value was suppressed")
		}
	}
}

func TestUnpackedAndForwardedCredentialReferences(t *testing.T) {
	t.Parallel()
	key := "private" + "_key"
	prefix := "owner, separator, " + key + " = "
	unpack := "record[3:].partition(\":\")"
	for _, src := range []string{
		prefix + unpack,
		"first, " + key + " = line.split('|')",
		"result = provider.configure(\n    cert=cert,\n    " + key + "=local_" + key + ",\n)",
		"load(" + key + "=" + key + ")",
	} {
		if got := Scan([]byte(src)); len(got) != 0 {
			t.Fatalf("computed source reported as a credential: %+v", got)
		}
	}
	for _, src := range []string{
		key + " = " + unpack,
		prefix + "'" + unpack + "'",
		prefix + "record[3:].partition(\"embedded-value-12345\")",
		prefix + "record[\"embedded-value-12345\":].split('|')",
		prefix + unpack + " + other",
		key + "=local_" + key + ",",
		"load(" + key + "='local_" + key + "')",
		"load(" + key + "=local_value_12345)",
	} {
		data := []byte(src)
		got := Scan(data)
		if len(got) != 1 || bytes.Equal(Redact(data, got), data) {
			t.Fatalf("literal or ambiguous assignment escaped review: %+v", got)
		}
	}
}

func TestConditionalSourceLabelsStayMaskedWithoutDemotingJSON(t *testing.T) {
	t.Parallel()
	key, label := "credential_source", "environment"
	pair := quotedJSONFixturePair(key, label)
	tail := " if enabled else None,"
	body := []byte(pair + tail)
	got := Scan(body)
	if len(got) != 1 || got[0].Confidence >= .90 || bytes.Contains(Redact(body, got), []byte(label)) {
		t.Fatal("conditional source descriptor lost masking or retained JSON confidence")
	}
	for _, src := range []string{
		"{" + pair + "}", pair + " if enabled else user_input,",
		quotedJSONFixturePair("credential", label) + tail,
		quotedJSONFixturePair(key, "different-value-189") + tail,
		quotedJSONFixturePair(key, "a_long_identifier_like_payload") + tail,
		pair + " + \"other\"" + tail,
	} {
		got := Scan([]byte(src))
		if len(got) != 1 || got[0].Confidence < .90 {
			t.Fatalf("credential-bearing field lost high-confidence review: %+v", got)
		}
	}
}

func TestCallLabelsUseLiteralEvidenceAndKeepAssignmentRedacted(t *testing.T) {
	t.Parallel()
	prefix := "api" + "_key = "
	for _, tc := range []struct{ callee, label, quote string }{
		{"generate_api_key", "audio_client", "\""},
		{"registry.factory.issue", "WORKSHOP_USER", "'"},
		{"issue", "report_reader", "\""},
	} {
		literal := tc.quote + tc.label + tc.quote
		expr := tc.callee + "(" + literal + ")"
		data := []byte(prefix + expr + "  # keep")
		direct, got := Scan([]byte(prefix+literal)), Scan(data)
		if len(got) != 1 || len(direct) != 1 || got[0].Confidence >= .90 || got[0].Confidence != direct[0].Confidence {
			t.Fatal("call syntax inflated the confidence of a symbolic argument or suppressed its review")
		}
		want := prefix + strings.Repeat("*", len(expr)) + "  # keep"
		if got[0].Kind != "secret_assignment" || string(Redact(data, got)) != want {
			t.Fatal("call lost its source range or was not completely masked")
		}
	}
}

func TestCallLabelsDoNotDowngradeAmbiguousOrCredentialBearingAssignments(t *testing.T) {
	t.Parallel()
	prefix := "client" + "_secret = "
	for _, expr := range []string{
		`generate_api_key("audio_client7")`,
		`generate_api_key("audio-client")`,
		`generate_api_key("AudioClient")`,
		`generate_api_key("audio_client", ref)`,
		`generate_api_key("audio" + "_client")`,
		`generate_api_key("audio_client"`,
		`generate_api_key("audio_client") + tail`,
		`generate_api_key("a_long_identifier_like_payload")`,
		`"generate_api_key('audio_client')"`,
		`"a_long_identifier_like_payload"`,
	} {
		data := []byte(prefix + expr)
		got := Scan(data)
		if len(got) != 1 || got[0].Confidence < .90 || bytes.Contains(Redact(data, got), []byte("audio")) {
			t.Fatal("ambiguous or credential-bearing assignment lost high-confidence review")
		}
	}
}

func TestSplitAssignmentsRetainCompleteSourceSpans(t *testing.T) {
	t.Parallel()
	left, right := "Q7a-", "xPp0.mrf2+6DqkL9Wg"
	for _, parts := range []string{"'" + left + "' + '" + right + "'", "\"" + left + "\" \"" + right + "\"", "'" + left + "' +\n \"" + right + "\""} {
		prefix := "pass" + "word = "
		data := []byte(prefix + parts + ", keep")
		got := Scan(data)
		if len(got) != 1 || got[0].Confidence < .90 || got[0].StartByte != len(prefix)+1 || got[0].EndByte != len(prefix)+len(parts)-1 {
			t.Fatal("split assignment missing full high-confidence evidence")
		}
		redacted := string(Redact(data, got))
		if strings.Contains(redacted, left) || strings.Contains(redacted, right) || !strings.HasSuffix(redacted, ", keep") || len(data) != len(redacted) {
			t.Fatal("split value or metadata was incorrectly redacted")
		}
	}
}

func TestLiteralBearingExpressionsKeepTheirPayloadMasked(t *testing.T) {
	t.Parallel()
	payload := "K8xh7qpV" + "2QPM4zbhA0gY"
	for _, expr := range []string{
		"f(\"" + payload + "\")",
		"client.fromKey('" + payload + "')",
		"load(ref, \"" + payload + "\")",
		"\"" + payload + "\"",
		payload,
	} {
		data := []byte("api" + "_key = " + expr + ", keep")
		got := Scan(data)
		if len(got) != 1 || got[0].Confidence < .90 || strings.Contains(string(Redact(data, got)), payload) || !strings.HasSuffix(string(Redact(data, got)), ", keep") {
			t.Fatal("literal-bearing assignment was not completely masked")
		}
	}
	left, right := payload[:4], payload[4:]
	data := []byte(quotedJSONFixturePair("client_secret", left) + " + \"" + right + "\"")
	got := Scan(data)
	if len(got) != 1 || got[0].EndByte != len(data)-1 || strings.Contains(string(Redact(data, got)), right) {
		t.Fatal("joined literal in quoted field was truncated")
	}
}

func TestNonterminalCredentialMarkersRemainProtected(t *testing.T) {
	t.Parallel()
	for _, key := range []string{
		"api_key_prod", "password_backup", "clientSecretPrevious", "server.private-key.old",
		"oauth_token_secondary", "password3", "tokenizer_api_key_prod", "tokenizer_service_token_backup",
		"token_count", "model_token_limit", "secret_kind", "credential_policy", "apiKeyEnv", "api_key_backup_name",
	} {
		value := "Af90r5gs" + "x_m8ZCkT09uQ"
		data := []byte(quotedJSONFixturePair(key, value))
		got := Scan(data)
		if len(got) != 1 || got[0].Confidence < .90 || bytes.Contains(Redact(data, got), []byte(value)) {
			t.Errorf("credential field %s escaped source redaction", key)
		}
		attributes := map[string]any{key: value}
		redactions := 0
		redactReflect(reflect.ValueOf(&attributes), nil, &redactions)
		if attributes[key] != redactionToken || redactions != 1 {
			t.Errorf("credential field %s escaped bundle redaction", key)
		}
	}
}
