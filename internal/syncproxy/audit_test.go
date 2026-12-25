package syncproxy

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"testing"
)

func TestAuditHeadersAndBinaryBodyEncoding(t *testing.T) {
	headers := http.Header{
		"X-Multi":       {"one", "two"},
		"Authorization": {"secret"},
	}
	recorded := auditHeaders(headers, []string{"Authorization"})
	if recorded["X-Multi"] != "one, two" || recorded["Authorization"] != "***" {
		t.Fatalf("audited headers=%v", recorded)
	}
	binary := []byte{0, 1, 2, 255}
	encoded := encodeBody(binary)
	if encoded != "base64:"+base64.StdEncoding.EncodeToString(binary) {
		t.Fatalf("encoded body=%q", encoded)
	}
	decoded, err := decodeBody(encoded)
	if err != nil || !bytes.Equal(decoded, binary) {
		t.Fatalf("decoded=%v err=%v", decoded, err)
	}
}
