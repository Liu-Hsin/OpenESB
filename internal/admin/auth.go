package admin

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/openesb/forwardmq/pkg/esb"
)

const (
	// sessionTTL is how long a login stays valid.
	sessionTTL = 12 * time.Hour
	// sessionTokenBytes is the length of the random part of a session token.
	sessionTokenBytes = 32
)

// principal is the authenticated caller behind a request.
type principal struct {
	account     *esb.Account
	permissions map[esb.Permission]bool
	// staticToken marks a caller that authenticated with the shared
	// administrative token instead of an account. Such a caller holds
	// every permission.
	staticToken bool
}

// allow reports whether the principal holds the permission.
func (p *principal) allow(permission esb.Permission) bool {
	if p == nil {
		return false
	}
	if p.staticToken {
		return true
	}
	return p.permissions[permission]
}

// username returns a display name for the caller.
func (p *principal) username() string {
	if p == nil {
		return ""
	}
	if p.staticToken {
		return "api-token"
	}
	if p.account == nil {
		return ""
	}
	return p.account.Username
}

// role returns the role of the caller.
func (p *principal) role() esb.Role {
	if p == nil || p.account == nil {
		return ""
	}
	return p.account.Role
}

// authenticate resolves the caller behind a request.
//
// Two mechanisms are supported. A login session issued to a named account is
// preferred and carries the permissions of that account's role. The shared
// administrative token keeps working for automation and grants full access.
func (h *handler) authenticate(r *http.Request) (*principal, error) {
	if h.accountRepo != nil {
		if token := bearerToken(r); token != "" {
			session, err := h.accountRepo.GetSession(r.Context(), token)
			if err == nil && session != nil {
				if session.ExpiresAt > 0 && session.ExpiresAt <= time.Now().UnixMilli() {
					_ = h.accountRepo.DeleteSession(r.Context(), token)
					return nil, errors.New("session expired")
				}
				account, err := h.accountRepo.GetAccountByID(r.Context(), session.AccountID)
				if err == nil && account != nil && account.Enabled {
					return &principal{
						account:     account,
						permissions: permissionSet(account.Role),
					}, nil
				}
				_ = h.accountRepo.DeleteSession(r.Context(), token)
			}
		}
	}
	if h.cfg.APIToken != "" {
		token := adminToken(r)
		if token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(h.cfg.APIToken)) == 1 {
			return &principal{staticToken: true}, nil
		}
	}
	// Without a shared token and without an account repository there is no
	// way to authenticate anyone. The administrative service then runs in
	// an open mode, which keeps a minimal deployment usable.
	if h.cfg.APIToken == "" && h.accountRepo == nil {
		return &principal{staticToken: true}, nil
	}
	return nil, errors.New("authentication required")
}

// permissionSet expands a role into the set of permissions it grants.
func permissionSet(role esb.Role) map[esb.Permission]bool {
	set := make(map[esb.Permission]bool)
	for _, permission := range esb.PermissionsFor(role) {
		set[permission] = true
	}
	return set
}

// bearerToken extracts a login session token from the request.
func bearerToken(r *http.Request) string {
	authorization := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authorization) > 7 && strings.EqualFold(authorization[:7], "bearer ") {
		return strings.TrimSpace(authorization[7:])
	}
	return ""
}

// adminToken extracts the shared administrative token from the request.
func adminToken(r *http.Request) string {
	if token := strings.TrimSpace(r.Header.Get("X-Admin-Token")); token != "" {
		return token
	}
	return bearerToken(r)
}

// newSessionToken produces a random session token.
func newSessionToken() (string, error) {
	raw := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// requirePermission rejects a request whose caller lacks the permission.
func (h *handler) requirePermission(w http.ResponseWriter, r *http.Request, permission esb.Permission) (*principal, bool) {
	caller, err := h.authenticate(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
		return nil, false
	}
	if !caller.allow(permission) {
		writeError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permission")
		return nil, false
	}
	return caller, true
}

// sessionContext carries the authenticated caller through a request.
type sessionContextKey struct{}

func withPrincipal(ctx context.Context, caller *principal) context.Context {
	return context.WithValue(ctx, sessionContextKey{}, caller)
}

func principalFrom(ctx context.Context) *principal {
	caller, _ := ctx.Value(sessionContextKey{}).(*principal)
	return caller
}
