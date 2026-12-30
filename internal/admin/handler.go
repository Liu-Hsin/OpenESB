package admin

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
	"github.com/openesb/forwardmq/pkg/secretbox"
)

type Retryer interface {
	Retry(ctx context.Context, log *esb.CallLog) (*esb.CallLog, error)
}

type handler struct {
	cfg          AdminConfig
	cfgRepo      esb.ConfigRepo
	auditRepo    esb.AuditRepo
	accountRepo  esb.AccountRepo
	retryer      Retryer
	sealer       *secretbox.Box
	loginLimiter *loginLimiter
}

func NewHandler(cfg AdminConfig, cfgRepo esb.ConfigRepo, auditRepo esb.AuditRepo, retryer Retryer) http.Handler {
	return NewHandlerWithAccounts(cfg, cfgRepo, auditRepo, nil, retryer)
}

// NewHandlerWithAccounts builds a handler that also manages administrator
// accounts and login sessions.
func NewHandlerWithAccounts(
	cfg AdminConfig,
	cfgRepo esb.ConfigRepo,
	auditRepo esb.AuditRepo,
	accountRepo esb.AccountRepo,
	retryer Retryer,
) http.Handler {
	h := &handler{
		cfg: cfg.withDefaults(), cfgRepo: cfgRepo, auditRepo: auditRepo,
		accountRepo: accountRepo, retryer: retryer,
		loginLimiter: loginLimiterFromEnv(),
	}
	sealer, err := secretbox.FromEnv()
	if err != nil {
		slog.Default().Error("credential encryption unavailable", "error", err)
	} else {
		h.sealer = sealer
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/", h.handleAPI)
	mux.HandleFunc("/healthz", h.handleHealth)
	mux.HandleFunc("/Esb", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("/Esb/", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	if !h.cfg.DisableStatic {
		mux.HandleFunc("/", h.handleStatic)
	}
	return securityHeaders(mux)
}

const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"

// SecurityHeaders exposes the admin hardening middleware so process entry
// points can wrap routes mounted outside the admin handler (for example the
// shared /healthz/live and /healthz/ready endpoints).
func SecurityHeaders(next http.Handler) http.Handler { return securityHeaders(next) }

// securityHeaders adds the baseline browser hardening headers to every admin
// response: API JSON, static assets and health checks alike.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("X-Frame-Options", "DENY")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("Content-Security-Policy", contentSecurityPolicy)
		if r.TLS != nil {
			header.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

func (h *handler) handleAPI(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/api/auth/login":
		h.handleLogin(w, r)
		return
	case r.URL.Path == "/api/auth/logout":
		h.handleLogout(w, r)
		return
	case r.URL.Path == "/api/auth/session":
		h.handleSession(w, r)
		return
	case r.URL.Path == "/api/auth/roles":
		h.handleRoles(w, r)
		return
	case r.URL.Path == "/api/accounts" || strings.HasPrefix(r.URL.Path, "/api/accounts/"):
		h.handleAccounts(w, r)
		return
	}

	permission, ok := permissionForPath(r.URL.Path, r.Method)
	if !ok {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "API route not found")
		return
	}
	if _, allowed := h.requirePermission(w, r, permission); !allowed {
		return
	}
	switch {
	case r.URL.Path == "/api/systems" || strings.HasPrefix(r.URL.Path, "/api/systems/"):
		h.handleSystems(w, r)
	case r.URL.Path == "/api/services" || strings.HasPrefix(r.URL.Path, "/api/services/"):
		h.handleServices(w, r)
	case r.URL.Path == "/api/logs" || strings.HasPrefix(r.URL.Path, "/api/logs/"):
		h.handleLogs(w, r)
	case r.URL.Path == "/api/admin-audit":
		h.handleAdminAudit(w, r)
	default:
		writeError(w, http.StatusNotFound, "NOT_FOUND", "API route not found")
	}
}

// permissionForPath resolves the permission a request needs. It reports
// false when the path is not a known administrative route.
func permissionForPath(path, method string) (esb.Permission, bool) {
	switch {
	case path == "/api/systems" || strings.HasPrefix(path, "/api/systems/"):
		if method == http.MethodGet {
			return esb.PermissionSystemRead, true
		}
		return esb.PermissionSystemWrite, true
	case path == "/api/services" || strings.HasPrefix(path, "/api/services/"):
		if method == http.MethodGet {
			return esb.PermissionServiceRead, true
		}
		return esb.PermissionServiceWrite, true
	case path == "/api/admin-audit":
		return esb.PermissionAccountRead, true
	case path == "/api/logs" || strings.HasPrefix(path, "/api/logs/"):
		if strings.HasSuffix(path, "/retry") {
			return esb.PermissionLogRetry, true
		}
		if method == http.MethodGet {
			return esb.PermissionLogRead, true
		}
		return esb.PermissionLogRead, true
	default:
		return "", false
	}
}

// auditAdmin records one administrative mutation when the configuration
// repository supports audit persistence. Failures are logged and never block
// the operation itself.
func (h *handler) auditAdmin(r *http.Request, action, targetType, targetID, detail string) {
	repo, ok := h.cfgRepo.(esb.AdminAuditRepo)
	if !ok || r == nil {
		return
	}
	entry := &esb.AdminAuditEntry{
		Action: action, TargetType: targetType, TargetID: targetID, Detail: detail,
		CreatedAt: time.Now().UnixMilli(),
	}
	if caller, err := h.authenticate(r); err == nil && caller != nil {
		entry.Actor = caller.username()
		entry.Role = string(caller.role())
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
	defer cancel()
	if err := repo.InsertAdminAudit(ctx, entry); err != nil {
		slog.Default().Warn("admin audit write failed", "action", action, "target_id", targetID, "error", err)
	}
}

// auditAuth records an authentication lifecycle event (login success/failure,
// logout) with an explicit actor and role so unauthenticated login attempts
// never lose the attempted username or panic on missing principal. Callers
// must pass only non-sensitive detail category strings — never passwords or tokens.
func (h *handler) auditAuth(r *http.Request, actor, role, action, targetID, detail string) {
	repo, ok := h.cfgRepo.(esb.AdminAuditRepo)
	if !ok || r == nil {
		return
	}
	entry := &esb.AdminAuditEntry{
		Actor: actor, Role: role, Action: action,
		TargetType: "session", TargetID: targetID, Detail: detail,
		CreatedAt: time.Now().UnixMilli(),
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
	defer cancel()
	if err := repo.InsertAdminAudit(ctx, entry); err != nil {
		slog.Default().Warn("auth admin audit write failed", "action", action, "error", err)
	}
}

// authAuditDetail encodes non-sensitive request metadata (client IP, user
// agent and optional extra fields) as a JSON object for auth audit entries.
func authAuditDetail(clientIP string, r *http.Request, extra map[string]any) string {
	payload := map[string]any{}
	if clientIP != "" {
		payload["client_ip"] = clientIP
	}
	if r != nil {
		if ua := strings.TrimSpace(r.UserAgent()); ua != "" {
			if len(ua) > 256 {
				ua = ua[:256]
			}
			payload["user_agent"] = ua
		}
	}
	for key, value := range extra {
		payload[key] = value
	}
	if len(payload) == 0 {
		return ""
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"code": code, "message": message})
}

func (h *handler) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	sqliteOK := repoHealthy(h.cfgRepo, r.Context())
	mysqlOK := repoHealthy(h.auditRepo, r.Context())
	status := http.StatusOK
	if !sqliteOK || !mysqlOK {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, map[string]any{"status": map[bool]string{true: "ok", false: "error"}[sqliteOK && mysqlOK], "sqlite": sqliteOK, "mysql": mysqlOK})
}

func repoHealthy(repo any, ctx context.Context) bool {
	if repo == nil {
		return false
	}
	if pinger, ok := repo.(interface{ Ping(context.Context) error }); ok {
		return pinger.Ping(ctx) == nil
	}
	return true
}

func (h *handler) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	root, err := filepath.Abs(h.cfg.WebDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "static root unavailable")
		return
	}
	requestPath := strings.TrimPrefix(r.URL.Path, "/")
	cleaned := filepath.Clean(filepath.FromSlash(requestPath))
	if cleaned == "." {
		cleaned = "index.html"
	}
	full := filepath.Join(root, cleaned)
	relative, err := filepath.Rel(root, full)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		writeError(w, http.StatusBadRequest, "INVALID_PATH", "invalid path")
		return
	}
	info, err := os.Stat(full)
	if err == nil && !info.IsDir() {
		http.ServeFile(w, r, full)
		return
	}
	http.ServeFile(w, r, filepath.Join(root, "index.html"))
}
