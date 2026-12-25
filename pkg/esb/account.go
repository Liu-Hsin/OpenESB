package esb

// Permission is a single administrative capability. Permissions are
// granted through roles rather than assigned per account.
type Permission string

const (
	// PermissionDashboardRead allows viewing the overview dashboard.
	PermissionDashboardRead Permission = "dashboard:read"
	// PermissionLogRead allows querying call logs.
	PermissionLogRead Permission = "logs:read"
	// PermissionLogRetry allows replaying a failed call.
	PermissionLogRetry Permission = "logs:retry"
	// PermissionSystemRead allows viewing system configuration.
	PermissionSystemRead Permission = "systems:read"
	// PermissionSystemWrite allows creating and editing systems.
	PermissionSystemWrite Permission = "systems:write"
	// PermissionServiceRead allows viewing service configuration.
	PermissionServiceRead Permission = "services:read"
	// PermissionServiceWrite allows creating and editing services.
	PermissionServiceWrite Permission = "services:write"
	// PermissionAccountRead allows viewing accounts.
	PermissionAccountRead Permission = "accounts:read"
	// PermissionAccountWrite allows managing accounts.
	PermissionAccountWrite Permission = "accounts:write"
)

// Role names the built-in roles.
type Role string

const (
	// RoleAdmin may do everything, including account management.
	RoleAdmin Role = "admin"
	// RoleOperator may maintain systems and services but not accounts.
	RoleOperator Role = "operator"
	// RoleViewer may only read configuration and logs.
	RoleViewer Role = "viewer"
)

// Account is a named administrator of the management console.
type Account struct {
	ID           int64  `json:"id"`
	Username     string `json:"username"`
	DisplayName  string `json:"display_name"`
	Role         Role   `json:"role"`
	Enabled      bool   `json:"enabled"`
	PasswordHash string `json:"-"`
	CreatedAt    int64  `json:"created_at"`
	UpdatedAt    int64  `json:"updated_at"`
}

// Session is an issued login token.
type Session struct {
	Token     string `json:"token"`
	AccountID int64  `json:"account_id"`
	ExpiresAt int64  `json:"expires_at"`
}

// AllPermissions lists every permission the console knows about.
var AllPermissions = []Permission{
	PermissionDashboardRead,
	PermissionLogRead,
	PermissionLogRetry,
	PermissionSystemRead,
	PermissionSystemWrite,
	PermissionServiceRead,
	PermissionServiceWrite,
	PermissionAccountRead,
	PermissionAccountWrite,
}

// AllRoles lists the built-in roles.
var AllRoles = []Role{RoleAdmin, RoleOperator, RoleViewer}

// RolePermissions maps each built-in role to the permissions it grants.
//
// The administrator role holds every permission, the operator role maintains
// configuration and retries calls, and the viewer role is read only.
var RolePermissions = map[Role][]Permission{
	RoleAdmin: {
		PermissionDashboardRead,
		PermissionLogRead,
		PermissionLogRetry,
		PermissionSystemRead,
		PermissionSystemWrite,
		PermissionServiceRead,
		PermissionServiceWrite,
		PermissionAccountRead,
		PermissionAccountWrite,
	},
	RoleOperator: {
		PermissionDashboardRead,
		PermissionLogRead,
		PermissionLogRetry,
		PermissionSystemRead,
		PermissionSystemWrite,
		PermissionServiceRead,
		PermissionServiceWrite,
	},
	RoleViewer: {
		PermissionDashboardRead,
		PermissionLogRead,
		PermissionSystemRead,
		PermissionServiceRead,
	},
}

// RoleLabel returns the human readable name of a role.
func RoleLabel(role Role) string {
	switch role {
	case RoleAdmin:
		return "管理员"
	case RoleOperator:
		return "运维"
	case RoleViewer:
		return "只读"
	default:
		return string(role)
	}
}

// PermissionLabel returns the human readable name of a permission.
func PermissionLabel(permission Permission) string {
	switch permission {
	case PermissionDashboardRead:
		return "查看概览仪表盘"
	case PermissionLogRead:
		return "查看调用日志"
	case PermissionLogRetry:
		return "重试失败调用"
	case PermissionSystemRead:
		return "查看系统配置"
	case PermissionSystemWrite:
		return "维护系统配置"
	case PermissionServiceRead:
		return "查看服务配置"
	case PermissionServiceWrite:
		return "维护服务配置"
	case PermissionAccountRead:
		return "查看账号"
	case PermissionAccountWrite:
		return "管理账号"
	default:
		return string(permission)
	}
}

// ValidRole reports whether the role is one of the built-in roles.
func ValidRole(role Role) bool {
	for _, candidate := range AllRoles {
		if candidate == role {
			return true
		}
	}
	return false
}

// PermissionsFor returns the permissions granted by a role.
func PermissionsFor(role Role) []Permission {
	return RolePermissions[role]
}

// RoleHasPermission reports whether the role grants the given permission.
func RoleHasPermission(role Role, permission Permission) bool {
	for _, granted := range RolePermissions[role] {
		if granted == permission {
			return true
		}
	}
	return false
}
