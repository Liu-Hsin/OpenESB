package esb

import "context"

// AdminAuditEntry records one administrative mutation (account, system,
// service or manual retry) for compliance traceability.
type AdminAuditEntry struct {
	ID         int64  `json:"id"`
	Actor      string `json:"actor"`
	Role       string `json:"role"`
	Action     string `json:"action"`
	TargetType string `json:"target_type"`
	TargetID   string `json:"target_id"`
	Detail     string `json:"detail"`
	CreatedAt  int64  `json:"created_at"`
}

// AdminAuditRepo stores administrative audit records. Repositories that do
// not implement it simply skip admin audit logging.
type AdminAuditRepo interface {
	InsertAdminAudit(ctx context.Context, entry *AdminAuditEntry) error
	ListAdminAudit(ctx context.Context, limit int) ([]AdminAuditEntry, error)
	// DeleteAdminAuditBefore removes audit records created before cutoffMillis
	// (Unix epoch milliseconds) and returns the number of rows removed. It
	// backs the ESB_ADMIN_AUDIT_RETENTION_DAYS retention job in esb-admin.
	DeleteAdminAuditBefore(ctx context.Context, cutoffMillis int64) (int64, error)
}
