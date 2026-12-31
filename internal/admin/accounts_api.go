package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
	"github.com/openesb/forwardmq/pkg/password"
)

// errInvalidAccount reports a payload that does not describe a usable
// account.
var errInvalidAccount = errors.New("invalid account")

// errWeakPassword reports a password rejected by the runtime strength policy.
// The message is deliberately generic so callers do not learn which rule
// matched.
var errWeakPassword = errors.New("password does not meet the required strength")

// loginRequest carries the credentials of a sign-in attempt.
type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// sessionResponse describes the signed-in account.
type sessionResponse struct {
	Authenticated bool              `json:"authenticated"`
	Username      string            `json:"username"`
	DisplayName   string            `json:"display_name"`
	Role          string            `json:"role"`
	RoleLabel     string            `json:"role_label"`
	Permissions   []string          `json:"permissions"`
	Token         string            `json:"token,omitempty"`
	ExpiresAt     int64             `json:"expires_at,omitempty"`
	Roles         []roleDescription `json:"roles,omitempty"`
}

// roleDescription describes a built-in role and what it grants.
type roleDescription struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Permissions []string `json:"permissions"`
}

// accountPayload is the administrative representation of an account.
type accountPayload struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	RoleLabel   string `json:"role_label"`
	Enabled     bool   `json:"enabled"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
}

// accountInput is the administrative payload for creating or updating an
// account.
type accountInput struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	// Enabled is a pointer so a PUT that omits the field is distinguishable
	// from an explicit false. Omitted on update inherits the stored value;
	// omitted on create defaults to true.
	Enabled  *bool  `json:"enabled"`
	Password string `json:"password"`
}

// accountChange reports what changed during buildAccount so the update
// handler can decide whether existing sessions must be revoked.
type accountChange struct {
	passwordChanged bool
	roleChanged     bool
	disabled        bool
}

// requiresSessionRevocation reports whether the change invalidates the
// authorization of sessions issued to the old account state.
func (c accountChange) requiresSessionRevocation() bool {
	return c.passwordChanged || c.roleChanged || c.disabled
}

// handleLogin authenticates a user and issues a session.
func (h *handler) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	if h.accountRepo == nil {
		writeError(w, http.StatusServiceUnavailable, "ACCOUNTS_UNAVAILABLE", "account repository unavailable")
		return
	}
	var input loginRequest
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid credentials payload")
		return
	}
	// decodeJSON already caps the request body at 1 MB, but even that much
	// data may legally decode into one huge username. Cap the credential
	// fields themselves: the login limiter embeds the username verbatim in
	// its LRU keys, so an oversized username would amplify memory per
	// request. Lengths are measured in bytes, matching the 64-byte username
	// cap enforced by buildAccount. The check runs before any limiter state
	// is read or written, so oversized payloads cost nothing, cannot pollute
	// limiter keys and do not reveal whether a username exists.
	const (
		maxLoginUsernameBytes = 128
		maxLoginPasswordBytes = 1024
	)
	if len(input.Username) > maxLoginUsernameBytes || len(input.Password) > maxLoginPasswordBytes {
		writeError(w, http.StatusBadRequest, "INVALID_PARAM", "credentials exceed the allowed length")
		return
	}
	username := strings.TrimSpace(input.Username)
	limiter := h.loginLimiter
	if limiter == nil {
		limiter = newLoginLimiter(defaultLoginLimiterConfig())
	}
	clientIP := limiter.clientIP(r)
	if blocked, retryAfter := limiter.blocked(clientIP, username); blocked {
		h.auditAuth(r, username, "", "auth.login.failure", username, "rate_limited")
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		writeError(w, http.StatusTooManyRequests, "TOO_MANY_ATTEMPTS", "too many failed login attempts")
		return
	}
	fail := func(reason string) {
		limiter.recordFailure(clientIP, username)
		h.auditAuth(r, username, "", "auth.login.failure", username, reason)
		writeError(w, http.StatusUnauthorized, "INVALID_CREDENTIALS", "invalid username or password")
	}
	if username == "" || input.Password == "" {
		fail("invalid_credentials")
		return
	}
	account, err := h.accountRepo.GetAccountByUsername(r.Context(), username)
	// Unknown, disabled or unreadable accounts must still execute a full
	// PBKDF2 verification so response latency cannot be used to enumerate
	// valid usernames. Never short-circuit the verification with ||.
	verified := false
	if err != nil || account == nil || !account.Enabled {
		verified = password.VerifyDummy(input.Password)
	} else {
		verified = password.Verify(account.PasswordHash, input.Password)
	}
	if err != nil || account == nil || !account.Enabled || !verified {
		reason := "invalid_credentials"
		if err == nil && account != nil && !account.Enabled {
			reason = "account_disabled"
		}
		fail(reason)
		return
	}
	limiter.recordSuccess(clientIP, username)
	token, err := newSessionToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "could not issue session")
		return
	}
	expiresAt := time.Now().Add(sessionTTL).UnixMilli()
	session := &esb.Session{Token: token, AccountID: account.ID, ExpiresAt: expiresAt}
	if err := h.accountRepo.CreateSession(r.Context(), session); err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "could not store session")
		return
	}
	loginDetail := authAuditDetail(clientIP, r, map[string]any{"session_expires_at": expiresAt})
	h.auditAuth(r, account.Username, string(account.Role), "auth.login.success", account.Username, loginDetail)
	writeJSON(w, http.StatusOK, sessionResponse{
		Authenticated: true,
		Username:      account.Username,
		DisplayName:   account.DisplayName,
		Role:          string(account.Role),
		RoleLabel:     esb.RoleLabel(account.Role),
		Permissions:   permissionNames(account.Role),
		Token:         token,
		ExpiresAt:     expiresAt,
	})
}

// handleLogout discards the caller's session.
func (h *handler) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	if h.accountRepo == nil {
		writeError(w, http.StatusServiceUnavailable, "ACCOUNTS_UNAVAILABLE", "account repository unavailable")
		return
	}
	// Resolve the caller before deleting the session so logout audit carries
	// the real actor/role. Never store the raw session token.
	caller, _ := h.authenticate(r)
	if token := bearerToken(r); token != "" {
		_ = h.accountRepo.DeleteSession(r.Context(), token)
	}
	actor, role := "", ""
	if caller != nil {
		actor = caller.username()
		role = string(caller.role())
	}
	clientIP := remoteHost(r.RemoteAddr)
	if h.loginLimiter != nil {
		clientIP = h.loginLimiter.clientIP(r)
	}
	logoutDetail := authAuditDetail(clientIP, r, nil)
	h.auditAuth(r, actor, role, "auth.logout", actor, logoutDetail)
	w.WriteHeader(http.StatusNoContent)
}

// handleSession reports the signed-in account.
func (h *handler) handleSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	caller, err := h.authenticate(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
		return
	}
	response := sessionResponse{
		Authenticated: true,
		Username:      caller.username(),
		Role:          string(caller.role()),
		RoleLabel:     esb.RoleLabel(caller.role()),
		Permissions:   permissionNames(caller.role()),
	}
	if caller.account != nil {
		response.DisplayName = caller.account.DisplayName
	}
	writeJSON(w, http.StatusOK, response)
}

// handleRoles lists the built-in roles and their permissions.
func (h *handler) handleRoles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	descriptions := make([]roleDescription, 0, len(esb.AllRoles))
	for _, role := range esb.AllRoles {
		descriptions = append(descriptions, roleDescription{
			Key:         string(role),
			Label:       esb.RoleLabel(role),
			Permissions: permissionNames(role),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": descriptions})
}

// handleAccounts manages administrator accounts.
func (h *handler) handleAccounts(w http.ResponseWriter, r *http.Request) {
	if h.accountRepo == nil {
		writeError(w, http.StatusServiceUnavailable, "ACCOUNTS_UNAVAILABLE", "account repository unavailable")
		return
	}
	id, isCollection := parseResourceID(r.URL.Path, "/api/accounts")
	switch {
	case r.Method == http.MethodGet && isCollection:
		if _, allowed := h.requirePermission(w, r, esb.PermissionAccountRead); !allowed {
			return
		}
		items, err := h.accountRepo.ListAccounts(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "INTERNAL", "could not list accounts")
			return
		}
		payloads := make([]accountPayload, 0, len(items))
		for _, item := range items {
			payloads = append(payloads, newAccountPayload(item))
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": payloads})
	case r.Method == http.MethodPost && isCollection:
		if _, allowed := h.requirePermission(w, r, esb.PermissionAccountWrite); !allowed {
			return
		}
		var input accountInput
		if err := decodeJSON(r, &input); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid account payload")
			return
		}
		account, _, err := h.buildAccount(&input, nil)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", err.Error())
			return
		}
		if err := h.accountRepo.CreateAccount(r.Context(), account); err != nil {
			mapRepoError(w, err)
			return
		}
		h.auditAdmin(r, "account.create", "account", strconv.FormatInt(account.ID, 10),
			fmt.Sprintf("username=%s role=%s enabled=%t", account.Username, account.Role, account.Enabled))
		writeJSON(w, http.StatusCreated, newAccountPayload(*account))
	case r.Method == http.MethodPut && !isCollection:
		caller, allowed := h.requirePermission(w, r, esb.PermissionAccountWrite)
		if !allowed {
			return
		}
		if id < 1 {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid account id")
			return
		}
		existing, err := h.accountRepo.GetAccountByID(r.Context(), id)
		if err != nil {
			mapRepoError(w, err)
			return
		}
		var input accountInput
		if err := decodeJSON(r, &input); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid account payload")
			return
		}
		account, changes, buildErr := h.buildAccount(&input, existing)
		if buildErr != nil {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", buildErr.Error())
			return
		}
		account.ID = id
		if caller != nil && caller.account != nil && caller.account.ID == existing.ID &&
			(!account.Enabled || account.Role != esb.RoleAdmin) {
			writeError(w, http.StatusConflict, "SELF_ACCOUNT", "cannot disable or demote the account used by the current session")
			return
		}
		if existing.Enabled && existing.Role == esb.RoleAdmin &&
			(!account.Enabled || account.Role != esb.RoleAdmin) {
			otherAdmin, err := h.hasOtherEnabledAdmin(r.Context(), existing.ID)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "INTERNAL", "could not verify administrator accounts")
				return
			}
			if !otherAdmin {
				writeError(w, http.StatusConflict, "LAST_ADMIN", "at least one enabled administrator account must remain")
				return
			}
		}
		if err := h.accountRepo.UpdateAccount(r.Context(), account); err != nil {
			mapRepoError(w, err)
			return
		}
		// Only changes that alter authorization or credentials revoke
		// sessions. Cosmetic edits such as display_name keep the account
		// signed in.
		if changes.requiresSessionRevocation() {
			_ = h.accountRepo.DeleteSessionsForAccount(r.Context(), id)
		}
		h.auditAdmin(r, "account.update", "account", strconv.FormatInt(id, 10),
			fmt.Sprintf("username=%s role=%s->%s enabled=%t->%t password_changed=%t",
				account.Username, existing.Role, account.Role, existing.Enabled, account.Enabled,
				account.PasswordHash != existing.PasswordHash))
		writeJSON(w, http.StatusOK, newAccountPayload(*account))
	case r.Method == http.MethodDelete && !isCollection:
		caller, allowed := h.requirePermission(w, r, esb.PermissionAccountWrite)
		if !allowed {
			return
		}
		if id < 1 {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid account id")
			return
		}
		existing, err := h.accountRepo.GetAccountByID(r.Context(), id)
		if err != nil {
			mapRepoError(w, err)
			return
		}
		if caller != nil && caller.account != nil && caller.account.ID == existing.ID {
			writeError(w, http.StatusConflict, "SELF_ACCOUNT", "cannot delete the account used by the current session")
			return
		}
		if existing.Enabled && existing.Role == esb.RoleAdmin {
			otherAdmin, err := h.hasOtherEnabledAdmin(r.Context(), existing.ID)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "INTERNAL", "could not verify administrator accounts")
				return
			}
			if !otherAdmin {
				writeError(w, http.StatusConflict, "LAST_ADMIN", "at least one enabled administrator account must remain")
				return
			}
		}
		if err := h.accountRepo.DeleteAccount(r.Context(), id); err != nil {
			mapRepoError(w, err)
			return
		}
		h.auditAdmin(r, "account.delete", "account", strconv.FormatInt(id, 10),
			fmt.Sprintf("username=%s role=%s", existing.Username, existing.Role))
		w.WriteHeader(http.StatusNoContent)
	default:
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
	}
}

// hasOtherEnabledAdmin reports whether an enabled administrator other than
// excludeID exists. It is the invariant behind the LAST_ADMIN guard.
func (h *handler) hasOtherEnabledAdmin(ctx context.Context, excludeID int64) (bool, error) {
	accounts, err := h.accountRepo.ListAccounts(ctx)
	if err != nil {
		return false, err
	}
	for _, item := range accounts {
		if item.ID != excludeID && item.Enabled && item.Role == esb.RoleAdmin {
			return true, nil
		}
	}
	return false, nil
}

// buildAccount converts an administrative payload into a persistable
// account. An empty password keeps the stored hash untouched.
func (h *handler) buildAccount(input *accountInput, existing *esb.Account) (*esb.Account, accountChange, error) {
	account := &esb.Account{
		Username:    strings.TrimSpace(input.Username),
		DisplayName: strings.TrimSpace(input.DisplayName),
		Role:        esb.Role(strings.TrimSpace(strings.ToLower(input.Role))),
	}
	switch {
	case input.Enabled != nil:
		account.Enabled = *input.Enabled
	case existing != nil:
		account.Enabled = existing.Enabled
	default:
		account.Enabled = true
	}
	var changes accountChange
	if existing != nil {
		account.ID = existing.ID
		account.CreatedAt = existing.CreatedAt
		account.PasswordHash = existing.PasswordHash
	}
	if account.Username == "" || len(account.Username) > 64 {
		return nil, changes, errInvalidAccount
	}
	if len(account.DisplayName) > 128 {
		return nil, changes, errInvalidAccount
	}
	if !esb.ValidRole(account.Role) {
		return nil, changes, errInvalidAccount
	}
	if secret := input.Password; secret != "" {
		if err := ValidatePasswordStrength(secret); err != nil {
			return nil, changes, errWeakPassword
		}
		hashed, err := password.Hash(secret)
		if err != nil {
			return nil, changes, errInvalidAccount
		}
		account.PasswordHash = hashed
		changes.passwordChanged = true
	}
	if account.PasswordHash == "" {
		return nil, changes, errInvalidAccount
	}
	if existing != nil {
		changes.roleChanged = existing.Role != account.Role
		changes.disabled = !account.Enabled
	}
	return account, changes, nil
}

// newAccountPayload renders an account for the management console.
func newAccountPayload(account esb.Account) accountPayload {
	return accountPayload{
		ID:          account.ID,
		Username:    account.Username,
		DisplayName: account.DisplayName,
		Role:        string(account.Role),
		RoleLabel:   esb.RoleLabel(account.Role),
		Enabled:     account.Enabled,
		CreatedAt:   account.CreatedAt,
		UpdatedAt:   account.UpdatedAt,
	}
}

// permissionNames lists the permission keys granted by a role.
func permissionNames(role esb.Role) []string {
	permissions := esb.PermissionsFor(role)
	names := make([]string, 0, len(permissions))
	for _, permission := range permissions {
		names = append(names, string(permission))
	}
	return names
}
