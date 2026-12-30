package esb

import "context"

// AdminAuditQuery is the filter and pagination input for querying
// sys_admin_audit records.
type AdminAuditQuery struct {
	Actor      string
	Action     string
	TargetType string
	// StartTime and EndTime are inclusive Unix millisecond bounds; 0 means unset.
	StartTime int64
	EndTime   int64
	// Keyword performs a fuzzy match against detail or target_id.
	Keyword  string
	Page     int
	PageSize int
}

// AdminAuditQueryRepo is an optional capability for repositories that can
// page and filter administrative audit records. It is separate from
// AdminAuditRepo so existing implementations and mocks stay source-compatible.
type AdminAuditQueryRepo interface {
	QueryAdminAudit(ctx context.Context, filter AdminAuditQuery) ([]AdminAuditEntry, int64, error)
}
