package syncproxy

import (
	"bytes"
	"testing"
)

func TestTransformJSONMovesNestedFields(t *testing.T) {
	output, err := transformJSON([]byte(`{"order":{"number":42},"legacy":"value"}`),
		"application/json; charset=utf-8",
		`{"request_map":{"order.number":"id","legacy":"meta.value"}}`, true)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(output, []byte(`{"id":42,"meta":{"value":"value"},"order":{}}`)) {
		t.Fatalf("transformed JSON=%s", output)
	}
	response, err := transformJSON([]byte(`{"remote":{"code":"OK"}}`), "application/json",
		`{"response_map":{"remote.code":"result"}}`, false)
	if err != nil || !bytes.Equal(response, []byte(`{"remote":{},"result":"OK"}`)) {
		t.Fatalf("response mapping=%s err=%v", response, err)
	}
}

func TestTransformJSONPassesThroughNonJSONAndRejectsInvalidRules(t *testing.T) {
	body := []byte("plain text")
	output, err := transformJSON(body, "text/plain", `not-json`, true)
	if err != nil || !bytes.Equal(output, body) {
		t.Fatalf("non-JSON output=%q err=%v", output, err)
	}
	if _, err := transformJSON([]byte(`{"a":1}`), "application/json", `{"request_map":"invalid"}`, true); err == nil {
		t.Fatal("invalid mapping type should fail")
	}
	if _, err := transformJSON([]byte(`{"a":1}`), "application/json", `{}`, true); err == nil {
		t.Fatal("empty rule should fail")
	}
}

func TestTransformJSONDoesNotEscapeHTMLCharacters(t *testing.T) {
	output, err := transformJSON([]byte(`{"raw":"<a>&\"b\""}`), "application/json",
		`{"request_map":{"raw":"out"}}`, true)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(output, []byte(`{"out":"<a>&\"b\""}`)) {
		t.Fatalf("transformed JSON = %s, want unescaped HTML characters", output)
	}
	if bytes.Contains(output, []byte(`\u003c`)) || bytes.Contains(output, []byte(`\u0026`)) {
		t.Fatalf("output still HTML-escaped: %s", output)
	}
}
