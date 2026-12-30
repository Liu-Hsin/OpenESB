package configstore

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/openesb/forwardmq/pkg/esb"
)

var _ esb.AdminAuditQueryRepo = (*SQLiteStore)(nil)

// adminAuditColumns is a fixed whitelist of selected columns.
const adminAuditColumns = `id, actor, role, action, target_type, target_id, detail, created_at`

// QueryAdminAudit returns filtered administrative audit rows ordered by
// id DESC (fixed whitelist column) together with the matching total count.
// All filter values use parameter bindings; column names never come from input.
func (s *SQLiteStore) QueryAdminAudit(ctx context.Context, filter esb.AdminAuditQuery) ([]esb.AdminAuditEntry, int64, error) {
	if filter.Page < 1 {
		filter.Page = 1
	}
	if filter.PageSize < 1 {
		filter.PageSize = 20
	}
	if filter.PageSize > 100 {
		filter.PageSize = 100
	}
	if filter.Page-1 > math.MaxInt/filter.PageSize {
		return nil, 0, errors.New("admin audit page offset overflows")
	}

	conditions := make([]string, 0, 6)
	args := make([]any, 0, 6)
	if filter.Actor != "" {
		conditions = append(conditions, "actor = ?")
		args = append(args, filter.Actor)
	}
	if filter.Action != "" {
		conditions = append(conditions, "action = ?")
		args = append(args, filter.Action)
	}
	if filter.TargetType != "" {
		conditions = append(conditions, "target_type = ?")
		args = append(args, filter.TargetType)
	}
	if filter.StartTime > 0 {
		conditions = append(conditions, "created_at >= ?")
		args = append(args, filter.StartTime)
	}
	if filter.EndTime > 0 {
		conditions = append(conditions, "created_at <= ?")
		args = append(args, filter.EndTime)
	}
	if filter.Keyword != "" {
		pattern := "%" + escapeLikePattern(filter.Keyword) + "%"
		conditions = append(conditions, `(detail LIKE ? ESCAPE '\' OR target_id LIKE ? ESCAPE '\')`)
		args = append(args, pattern, pattern)
	}

	where := ""
	if len(conditions) > 0 {
		where = " WHERE " + strings.Join(conditions, " AND ")
	}

	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sys_admin_audit"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count admin audit: %w", err)
	}

	queryArgs := append(append([]any(nil), args...), filter.PageSize, (filter.Page-1)*filter.PageSize)
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+adminAuditColumns+" FROM sys_admin_audit"+where+" ORDER BY id DESC LIMIT ? OFFSET ?", queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("query admin audit: %w", err)
	}
	defer rows.Close()

	items := make([]esb.AdminAuditEntry, 0)
	for rows.Next() {
		var item esb.AdminAuditEntry
		if err := rows.Scan(&item.ID, &item.Actor, &item.Role, &item.Action,
			&item.TargetType, &item.TargetID, &item.Detail, &item.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("scan admin audit: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate admin audit: %w", err)
	}
	return items, total, nil
}

func escapeLikePattern(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(value)
}
