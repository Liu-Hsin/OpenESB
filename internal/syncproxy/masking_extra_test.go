package syncproxy

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
)

// TestMaskExtraSubstringSemanticsFixed documents and freezes the current
// case-insensitive substring semantics in matchesAuditMaskField: a field rule
// such as "token" matches any key CONTAINING "token", including unrelated words
// like "tokenizer". This false-positive behavior is the known current contract;
// upgrading to exact/segment-aware matching is deferred to L3 and must NOT be
// assumed by tests in L2.
func TestMaskExtraSubstringSemanticsFixed(t *testing.T) {
	fields := parseAuditMaskFields("token")
	if !matchesAuditMaskField("tokenizer", fields) || !matchesAuditMaskField("TOKENIZER", fields) {
		t.Fatal("current substring semantics must match tokenizer for rule token")
	}
	if !matchesAuditMaskField("access_token", fields) || !matchesAuditMaskField("X-Auth-Token-Value", fields) {
		t.Fatal("substring semantics should match composite token keys")
	}

	body := []byte(`{"token":"t1","tokenizer":"vocab-lib","token_count":42,"TOKENIZER_CFG":{"size":500},"ok":true}`)
	masked := maskAuditBody(body, fields, "application/json")
	var got map[string]any
	if err := json.Unmarshal(masked, &got); err != nil {
		t.Fatalf("masked output invalid JSON: %v", err)
	}
	if got["token"] != "***" || got["tokenizer"] != "***" || got["token_count"] != "***" || got["TOKENIZER_CFG"] != "***" {
		t.Fatalf("substring mask fields not applied as expected: %v", got)
	}
	if got["ok"] != true {
		t.Fatalf("non-matching key changed: %v", got)
	}
}

func TestMaskExtraMixedCaseAndSensitiveValueTypes(t *testing.T) {
	fields := parseAuditMaskFields("password, secret, card_no")
	body := []byte(`{
		"PaSsWoRd":"p1","PASS_WORD_HINT":"keep",
		"sEcReT":12345,"Secret_Null":null,
		"CARD_NO_LIST":[1,2,3],"card_no_extra":{"nested":"whole-replaced"},
		"card_number":"not-substring-of-card_no"
	}`)
	got := maskAuditBody(body, fields, "application/json; charset=UTF-8")
	var m map[string]any
	if err := json.Unmarshal(got, &m); err != nil {
		t.Fatal(err)
	}
	if m["PaSsWoRd"] != "***" || m["sEcReT"] != "***" || m["Secret_Null"] != "***" ||
		m["CARD_NO_LIST"] != "***" || m["card_no_extra"] != "***" {
		t.Fatalf("sensitive keys with scalar/array/null/object values must all become ***: %v", m)
	}
	// Substring boundary asymmetry: "card_no" is not a substring of "card_number", and
	// "password" is not a substring of "PASS_WORD_HINT" (underscore separator breaks it).
	if m["card_number"] != "not-substring-of-card_no" || m["PASS_WORD_HINT"] != "keep" {
		t.Fatalf("non-substring keys must be kept: %v", m)
	}
}

func TestMaskExtraNestedArraysAndNonStringJSONValues(t *testing.T) {
	fields := parseAuditMaskFields("api_key,token")
	body := []byte(`[
		[{"deep":[{"api_key":"a","keep":[1,"two",null,true,1.5e3]}]}],
		[{"items":[{"bearer_token":"b"}],"token_object":{"k":"v"}}],
		"plain-string-element",
		123
	]`)
	masked := maskAuditBody(body, fields, "application/json")
	var root []any
	if err := json.Unmarshal(masked, &root); err != nil {
		t.Fatalf("root array output invalid JSON: %v", err)
	}
	lvl1 := root[0].([]any)[0].(map[string]any)["deep"].([]any)[0].(map[string]any)
	if lvl1["api_key"] != "***" {
		t.Fatalf("deep array api_key not masked: %v", lvl1)
	}
	keep := lvl1["keep"].([]any)
	if len(keep) != 5 || keep[0] != float64(1) || keep[1] != "two" || keep[2] != nil || keep[3] != true || keep[4] != float64(1500) {
		t.Fatalf("non-sensitive array scalars altered: %v", keep)
	}
	second := root[1].([]any)[0].(map[string]any)
	if second["items"].([]any)[0].(map[string]any)["bearer_token"] != "***" || second["token_object"] != "***" {
		t.Fatalf("array nested token keys not masked: %v", second)
	}
	if root[2] != "plain-string-element" || root[3] != float64(123) {
		t.Fatalf("scalar root array elements altered: %v", root)
	}
}

func TestMaskExtraJSONStringValuesVsPlainStrings(t *testing.T) {
	fields := parseAuditMaskFields(defaultAuditMaskFieldsCSV)

	// Sensitive words inside a NON-sensitive string value (or JSON-in-string value)
	// are not inspected: only JSON object keys are matched.
	body := []byte(`{"note":"my password is hunter2 and token=abc","embedded_json":"{\"password\":\"leak?\"}","password":"real"}`)
	masked := maskAuditBody(body, fields, "application/json")
	var m map[string]any
	if err := json.Unmarshal(masked, &m); err != nil {
		t.Fatal(err)
	}
	if m["note"] != "my password is hunter2 and token=abc" {
		t.Fatalf("non-sensitive string value text must not be rewritten: %q", m["note"])
	}
	if m["embedded_json"] != `{"password":"leak?"}` {
		t.Fatalf("JSON-looking string value of non-sensitive key is not re-parsed under current semantics: %q", m["embedded_json"])
	}
	if m["password"] != "***" {
		t.Fatalf("sensitive key not masked: %v", m)
	}

	// Top-level JSON scalar/string payloads (not starting with '{' or '[') are returned verbatim.
	for _, raw := range []string{`"password=abc"`, `"token: abc"`, `12345`, `true`, `null`, `   `} {
		in := []byte(raw)
		if out := maskAuditBody(in, fields, "application/json"); string(out) != raw {
			t.Errorf("top-level non-object/array JSON %s changed to %s", raw, out)
		}
	}

	// Content-Type gate: empty CT defaults to JSON; vendor +json contains "json";
	// text/plain and form content types skip body masking even for JSON payloads.
	secret := `{"password":"p"}`
	if out := string(maskAuditBody([]byte(secret), fields, "")); out != `{"password":"***"}` {
		t.Errorf("empty content-type should be treated as JSON: %s", out)
	}
	if out := string(maskAuditBody([]byte(secret), fields, "application/vnd.openesb+json; charset=utf-8")); out != `{"password":"***"}` {
		t.Errorf("vendor +json content-type should be treated as JSON: %s", out)
	}
	for _, ct := range []string{"text/plain", "application/x-www-form-urlencoded", "application/octet-stream"} {
		if out := string(maskAuditBody([]byte(secret), fields, ct)); out != secret {
			t.Errorf("non-JSON content-type %s must leave body unchanged, got %s", ct, out)
		}
	}

	// Current trailing-data handling: valid second JSON value makes decoder.Decode(&extra) return nil
	// -> returned unchanged; trailing invalid garbage makes Decode return a non-nil syntax error
	// -> current code proceeds and re-encodes ONLY the masked first JSON value.
	multi := `{"password":"first"} {"password":"second"}`
	if out := string(maskAuditBody([]byte(multi), fields, "application/json")); out != multi {
		t.Errorf("multiple concatenated JSON values currently returned unchanged, got %s", out)
	}
	garbageTail := `{"password":"first"} trailing-garbage`
	out := string(maskAuditBody([]byte(garbageTail), fields, "application/json"))
	if out != `{"password":"***"}` {
		t.Errorf("trailing garbage currently re-encodes masked first value, got %s", out)
	}

	// Input byte slice is never mutated in place when masking succeeds.
	input := []byte(`{"token":"orig"}`)
	copyBefore := append([]byte(nil), input...)
	_ = maskAuditBody(input, fields, "application/json")
	if string(input) != string(copyBefore) {
		t.Fatalf("input byte slice mutated: %s", input)
	}
}

func TestMaskExtraFieldsEnvAndParserBoundaries(t *testing.T) {
	if got := parseAuditMaskFields(" Token , SECRET ,,  , password  ,token ,MiXeD_CaSe"); !reflect.DeepEqual(
		got, []string{"token", "secret", "password", "token", "mixed_case"}) {
		t.Fatalf("parseAuditMaskFields trim/lower/drop-empty/no-dedup mismatch: %#v", got)
	}
	if got := parseAuditMaskFields(""); got == nil || len(got) != 0 {
		t.Fatalf("empty CSV must return non-nil empty slice, got %#v", got)
	}
	if got := parseAuditMaskFields(" , , "); len(got) != 0 {
		t.Fatalf("whitespace-only CSV must yield no fields, got %#v", got)
	}
	// Direct empty-string rule must never match every key (guarded by field != "").
	if matchesAuditMaskField("password", []string{""}) {
		t.Fatal("empty field rule must not match keys")
	}

	t.Setenv(auditMaskFieldsEnv, "  SSN_Number , API_Key , ,")
	fields := auditMaskFieldsFromEnv()
	if !reflect.DeepEqual(fields, []string{"ssn_number", "api_key"}) {
		t.Fatalf("env fields = %#v", fields)
	}
	if got := maskAuditBody([]byte(`{"SSN_NUMBER":"123","api_key_v2":"k","password":"unmasked-by-custom-env"}`), fields, "application/json"); string(got) != `{"SSN_NUMBER":"***","api_key_v2":"***","password":"unmasked-by-custom-env"}` {
		t.Fatalf("custom env fields replace defaults instead of merging with them: %s", got)
	}

	// Unset env falls back to default 8-field CSV.
	orig, had := os.LookupEnv(auditMaskFieldsEnv)
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(auditMaskFieldsEnv, orig)
		} else {
			_ = os.Unsetenv(auditMaskFieldsEnv)
		}
	})
	_ = os.Unsetenv(auditMaskFieldsEnv)
	def := auditMaskFieldsFromEnv()
	if !reflect.DeepEqual(def, parseAuditMaskFields(defaultAuditMaskFieldsCSV)) || len(def) != 8 {
		t.Fatalf("unset env default fields = %#v", def)
	}
}

func TestMaskExtraHeaderCaseAndExactMatchBoundary(t *testing.T) {
	// auditHeaders uses strings.EqualFold (case-insensitive EXACT match), unlike body/params.
	headers := http.Header{
		"authorization":        {"lowercase-bearer"},
		"AUTHORIZATION":        {"uppercase-bearer"},
		"cOoKiE":               {"session=abc"},
		"X-CSRF-TOKEN":         {"csrf-token"},
		"Authorization-Backup": {"not-exact-match"},
		"X-Trace-Id":           {"a", "b"},
	}
	got := auditHeaders(headers, nil)
	for _, k := range []string{"authorization", "AUTHORIZATION", "cOoKiE", "X-CSRF-TOKEN"} {
		if got[k] != "***" {
			t.Errorf("case-insensitive header %s should mask, got %q", k, got[k])
		}
	}
	// Known boundary: non-default composite header names not in defaultSensitiveHeaders stay unmasked.
	if got["Authorization-Backup"] != "not-exact-match" {
		t.Errorf("header matching is exact EqualFold, Authorization-Backup currently kept: %q", got["Authorization-Backup"])
	}
	if got["X-Trace-Id"] != "a, b" {
		t.Errorf("multi-value non-sensitive header join = %q, want 'a, b'", got["X-Trace-Id"])
	}

	// nil sensitive list falls back to defaults; non-nil EMPTY slice disables header masking.
	if got := auditHeaders(http.Header{"Authorization": {"secret"}}, []string{}); got["Authorization"] != "secret" {
		t.Fatalf("explicit empty sensitive slice disables header masking under current code: %v", got)
	}
	if got := auditHeaders(http.Header{"X-My-Key": {"secret"}}, []string{"x-MY-key"}); got["X-My-Key"] != "***" {
		t.Fatalf("custom sensitive list EqualFold failed: %v", got)
	}

	// Query params share the substring semantics with JSON bodies (token also masks tokenizer).
	vals := url.Values{"tokenizer": {"v1"}, "TOKEN": {"v2", "v3"}, "keep": {"a", "b"}}
	masked := maskAuditParams(vals, parseAuditMaskFields("token"))
	if len(masked["tokenizer"]) != 1 || masked["tokenizer"][0] != "***" ||
		len(masked["TOKEN"]) != 1 || masked["TOKEN"][0] != "***" ||
		!reflect.DeepEqual(masked["keep"], []string{"a", "b"}) {
		t.Fatalf("maskAuditParams substring/case behavior mismatch: %v", masked)
	}
}

// TestMaskUnicodeEscapedSensitiveKeys guards against substring pre-filter
// bypasses via JSON unicode escapes in object keys (e.g. "password").
func TestMaskUnicodeEscapedSensitiveKeys(t *testing.T) {
	fields := parseAuditMaskFields(defaultAuditMaskFieldsCSV)
	cases := []struct {
		name string
		body string
	}{
		{"top level escaped password", `{"\u0070assword":"s3cr3t"}`},
		{"nested escaped token", `{"outer":{"\u0074oken":"abc"}}`},
		{"array escaped secret", `[{"\u0073ecret":"xyz"}]`},
		{"escaped non-sensitive alongside sensitive", `{"\u006eote":"keep","pass\u0077ord":"hide"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := string(maskAuditBody([]byte(tc.body), fields, "application/json"))
			var decoded any
			if err := json.Unmarshal([]byte(out), &decoded); err != nil {
				t.Fatalf("masked output is not valid JSON: %v (%s)", err, out)
			}
			for _, leaked := range []string{"s3cr3t", `"abc"`, `"xyz"`, `"hide"`} {
				if strings.Contains(out, leaked) {
					t.Fatalf("sensitive value leaked after unicode-escaped key (%q): %s", leaked, out)
				}
			}
			if tc.name == "escaped non-sensitive alongside sensitive" {
				m := decoded.(map[string]any)
				if m["note"] != "keep" || m["password"] != "***" {
					t.Fatalf("unexpected masked map: %v", m)
				}
			}
		})
	}
}

// TestMaskFastPathPreservesCleanBytes verifies the substring fast path keeps
// non-sensitive JSON byte-for-byte unchanged.
func TestMaskFastPathPreservesCleanBytes(t *testing.T) {
	fields := parseAuditMaskFields(defaultAuditMaskFieldsCSV)
	raw := `  {"username":"alice","amount":12.50,"ok":true}  `
	out := maskAuditBody([]byte(raw), fields, "application/json")
	if string(out) != raw {
		t.Fatalf("clean JSON bytes changed by fast path: %q -> %q", raw, string(out))
	}
}
