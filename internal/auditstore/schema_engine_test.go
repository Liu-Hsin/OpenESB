package auditstore

import (
	"strings"
	"testing"
)

// TestAuditSchemasPinInnoDBUTF8MB4 prevents new deployments from silently
// inheriting host MySQL defaults (e.g. MyISAM + utf8mb3) for audit/claim tables.
// InnoDB (3072-byte index limit) also safely accommodates the (128+128)
// utf8mb4 composite primary key, unlike MyISAM's 1000-byte limit.
func TestAuditSchemasPinInnoDBUTF8MB4(t *testing.T) {
	for name, ddl := range map[string]string{
		"esb_call_log":      auditSchema,
		"esb_request_claim": requestClaimSchema,
	} {
		if !strings.Contains(ddl, ") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4") {
			t.Errorf("%s DDL must pin InnoDB and utf8mb4: %s", name, ddl)
		}
	}
}
