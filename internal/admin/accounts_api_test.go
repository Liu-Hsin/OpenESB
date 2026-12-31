package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
	"github.com/openesb/forwardmq/pkg/password"
)

// memoryAccountRepo is an in-memory account repository for the tests.
type memoryAccountRepo struct {
	accounts []esb.Account
	sessions map[string]esb.Session
	nextID   int64
}

func newMemoryAccountRepo() *memoryAccountRepo {
	return &memoryAccountRepo{sessions: map[string]esb.Session{}, nextID: 1}
}

func (m *memoryAccountRepo) GetAccountByID(_ context.Context, id int64) (*esb.Account, error) {
	for _, item := range m.accounts {
		if item.ID == id {
			copied := item
			return &copied, nil
		}
	}
	return nil, esb.ErrNotFound
}

func (m *memoryAccountRepo) GetAccountByUsername(_ context.Context, username string) (*esb.Account, error) {
	for _, item := range m.accounts {
		if item.Username == username {
			copied := item
			return &copied, nil
		}
	}
	return nil, esb.ErrNotFound
}

func (m *memoryAccountRepo) ListAccounts(context.Context) ([]esb.Account, error) {
	return append([]esb.Account(nil), m.accounts...), nil
}

func (m *memoryAccountRepo) CreateAccount(_ context.Context, account *esb.Account) error {
	for _, item := range m.accounts {
		if item.Username == account.Username {
			return esb.ErrDuplicate
		}
	}
	account.ID = m.nextID
	m.nextID++
	m.accounts = append(m.accounts, *account)
	return nil
}

func (m *memoryAccountRepo) UpdateAccount(_ context.Context, account *esb.Account) error {
	for i, item := range m.accounts {
		if item.ID == account.ID {
			m.accounts[i] = *account
			return nil
		}
	}
	return esb.ErrNotFound
}

func (m *memoryAccountRepo) DeleteAccount(_ context.Context, id int64) error {
	for i, item := range m.accounts {
		if item.ID == id {
			m.accounts = append(m.accounts[:i], m.accounts[i+1:]...)
			return nil
		}
	}
	return esb.ErrNotFound
}

func (m *memoryAccountRepo) CreateSession(_ context.Context, session *esb.Session) error {
	m.sessions[session.Token] = *session
	return nil
}

func (m *memoryAccountRepo) GetSession(_ context.Context, token string) (*esb.Session, error) {
	session, ok := m.sessions[token]
	if !ok {
		return nil, esb.ErrNotFound
	}
	copied := session
	return &copied, nil
}

func (m *memoryAccountRepo) DeleteSession(_ context.Context, token string) error {
	delete(m.sessions, token)
	return nil
}

func (m *memoryAccountRepo) DeleteSessionsForAccount(_ context.Context, accountID int64) error {
	for token, session := range m.sessions {
		if session.AccountID == accountID {
			delete(m.sessions, token)
		}
	}
	return nil
}

func (m *memoryAccountRepo) PurgeExpiredSessions(context.Context, int64) error { return nil }

// seedAccount adds an account with the given role and password.
func (m *memoryAccountRepo) seedAccount(t *testing.T, username, secret string, role esb.Role, enabled bool) *esb.Account {
	t.Helper()
	hashed, err := password.Hash(secret)
	if err != nil {
		t.Fatal(err)
	}
	account := &esb.Account{
		Username: username, DisplayName: username, Role: role,
		Enabled: enabled, PasswordHash: hashed,
	}
	if err := m.CreateAccount(context.Background(), account); err != nil {
		t.Fatal(err)
	}
	return account
}

// accountHandler builds a handler backed by the in-memory repository.
func accountHandler(repo esb.AccountRepo) http.Handler {
	return NewHandlerWithAccounts(AdminConfig{StrictSSRF: true},
		&mockConfigRepo{}, &mockAuditRepo{}, repo, &mockRetryer{})
}

// login performs a sign-in and returns the session token.
func login(t *testing.T, handler http.Handler, username, secret string) string {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(`{"username":"`+username+`","password":"`+secret+`"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", response.Code, response.Body.String())
	}
	var payload sessionResponse
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	return payload.Token
}

func TestLoginIssuesSessionAndReportsPermissions(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "alice", "secret-pw", esb.RoleOperator, true)
	handler := accountHandler(repo)

	token := login(t, handler, "alice", "secret-pw")
	if token == "" {
		t.Fatal("login returned an empty token")
	}

	request := httptest.NewRequest(http.MethodGet, "/api/auth/session", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("session status=%d body=%s", response.Code, response.Body.String())
	}
	var payload sessionResponse
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Username != "alice" || payload.Role != string(esb.RoleOperator) {
		t.Fatalf("session = %+v", payload)
	}
	if !containsString(payload.Permissions, string(esb.PermissionServiceWrite)) {
		t.Fatalf("operator permissions = %v", payload.Permissions)
	}
	if containsString(payload.Permissions, string(esb.PermissionAccountWrite)) {
		t.Fatalf("operator received account management: %v", payload.Permissions)
	}
}

func TestLoginRejectsBadCredentials(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "alice", "secret-pw", esb.RoleAdmin, true)
	handler := accountHandler(repo)

	for _, payload := range []string{
		`{"username":"alice","password":"wrong"}`,
		`{"username":"nobody","password":"secret-pw"}`,
		`{"username":"","password":""}`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(payload))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized {
			t.Errorf("payload %s accepted: %d", payload, response.Code)
		}
	}
}

func TestLoginRejectsDisabledAccount(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "alice", "secret-pw", esb.RoleAdmin, false)
	handler := accountHandler(repo)

	request := httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(`{"username":"alice","password":"secret-pw"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("disabled account signed in: %d", response.Code)
	}
}

func TestLoginRejectsOversizedCredentials(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "alice", "secret-pw", esb.RoleAdmin, true)
	limiter := newLoginLimiter(defaultLoginLimiterConfig())
	h := &handler{
		cfg:          AdminConfig{StrictSSRF: true}.withDefaults(),
		cfgRepo:      &mockConfigRepo{},
		auditRepo:    &mockAuditRepo{},
		accountRepo:  repo,
		retryer:      &mockRetryer{},
		loginLimiter: limiter,
	}

	post := func(username, secret string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/auth/login",
			strings.NewReader(`{"username":"`+username+`","password":"`+secret+`"}`))
		response := httptest.NewRecorder()
		h.handleLogin(response, request)
		return response
	}

	// A username longer than 128 bytes is rejected before it can reach the
	// limiter whose LRU keys embed the username verbatim.
	response := post(strings.Repeat("u", 129), "secret-pw")
	assertErrorCode(t, response, http.StatusBadRequest, "INVALID_PARAM")

	// A password longer than 1024 bytes is rejected for the same reason.
	response = post("alice", strings.Repeat("p", 1025))
	assertErrorCode(t, response, http.StatusBadRequest, "INVALID_PARAM")

	limiter.mu.Lock()
	entries := len(limiter.entries)
	limiter.mu.Unlock()
	if entries != 0 {
		t.Fatalf("oversized credentials polluted the login limiter: %d entries", entries)
	}

	// Payloads at the boundary pass the length gate and reach credential
	// verification (401 for unknown user / wrong password, not 400).
	if response := post(strings.Repeat("u", 128), "secret-pw"); response.Code != http.StatusUnauthorized {
		t.Fatalf("128-byte username status=%d body=%s, want 401", response.Code, response.Body.String())
	}
	if response := post("alice", strings.Repeat("p", 1024)); response.Code != http.StatusUnauthorized {
		t.Fatalf("1024-byte password status=%d body=%s, want 401", response.Code, response.Body.String())
	}

	// Normal sign-in is unaffected.
	if response := post("alice", "secret-pw"); response.Code != http.StatusOK {
		t.Fatalf("normal login status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestLogoutInvalidatesSession(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "alice", "secret-pw", esb.RoleAdmin, true)
	handler := accountHandler(repo)
	token := login(t, handler, "alice", "secret-pw")

	logout := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	logout.Header.Set("Authorization", "Bearer "+token)
	logoutResponse := httptest.NewRecorder()
	handler.ServeHTTP(logoutResponse, logout)
	if logoutResponse.Code != http.StatusNoContent {
		t.Fatalf("logout status=%d", logoutResponse.Code)
	}

	session := httptest.NewRequest(http.MethodGet, "/api/auth/session", nil)
	session.Header.Set("Authorization", "Bearer "+token)
	sessionResponse := httptest.NewRecorder()
	handler.ServeHTTP(sessionResponse, session)
	if sessionResponse.Code != http.StatusUnauthorized {
		t.Fatalf("session survived logout: %d", sessionResponse.Code)
	}
}

func TestPermissionsAreEnforcedPerRoute(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "viewer", "secret-pw", esb.RoleViewer, true)
	handler := accountHandler(repo)
	token := login(t, handler, "viewer", "secret-pw")

	// A viewer may read systems.
	read := httptest.NewRequest(http.MethodGet, "/api/systems", nil)
	read.Header.Set("Authorization", "Bearer "+token)
	readResponse := httptest.NewRecorder()
	handler.ServeHTTP(readResponse, read)
	if readResponse.Code != http.StatusOK {
		t.Fatalf("viewer could not read systems: %d", readResponse.Code)
	}

	// A viewer may not write systems.
	write := httptest.NewRequest(http.MethodPost, "/api/systems",
		strings.NewReader(`{"system_code":"A","description":"x","enabled":true}`))
	write.Header.Set("Authorization", "Bearer "+token)
	writeResponse := httptest.NewRecorder()
	handler.ServeHTTP(writeResponse, write)
	if writeResponse.Code != http.StatusForbidden {
		t.Fatalf("viewer could write systems: %d", writeResponse.Code)
	}

	// A viewer may not manage accounts.
	accounts := httptest.NewRequest(http.MethodGet, "/api/accounts", nil)
	accounts.Header.Set("Authorization", "Bearer "+token)
	accountsResponse := httptest.NewRecorder()
	handler.ServeHTTP(accountsResponse, accounts)
	if accountsResponse.Code != http.StatusForbidden {
		t.Fatalf("viewer could read accounts: %d", accountsResponse.Code)
	}
}

func TestOperatorCannotManageAccounts(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "op", "secret-pw", esb.RoleOperator, true)
	handler := accountHandler(repo)
	token := login(t, handler, "op", "secret-pw")

	request := httptest.NewRequest(http.MethodPost, "/api/accounts",
		strings.NewReader(`{"username":"new","display_name":"new","role":"admin","enabled":true,"password":"Str0ng-Pass-1"}`))
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("operator created an account: %d body=%s", response.Code, response.Body.String())
	}
}

func TestUnauthenticatedRequestIsRejected(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "alice", "secret-pw", esb.RoleAdmin, true)
	handler := accountHandler(repo)

	request := httptest.NewRequest(http.MethodGet, "/api/systems", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated request accepted: %d", response.Code)
	}
}

func TestAdminCanManageAccounts(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "root", "secret-pw", esb.RoleAdmin, true)
	handler := accountHandler(repo)
	token := login(t, handler, "root", "secret-pw")

	create := httptest.NewRequest(http.MethodPost, "/api/accounts",
		strings.NewReader(`{"username":"bob","display_name":"Bob","role":"operator","enabled":true,"password":"bob-Str0ng-Pass-1"}`))
	create.Header.Set("Authorization", "Bearer "+token)
	createResponse := httptest.NewRecorder()
	handler.ServeHTTP(createResponse, create)
	if createResponse.Code != http.StatusCreated {
		t.Fatalf("create account status=%d body=%s", createResponse.Code, createResponse.Body.String())
	}
	if strings.Contains(createResponse.Body.String(), "bob-pw") {
		t.Fatalf("password leaked: %s", createResponse.Body.String())
	}

	// The new account can sign in and inherits its role.
	bobToken := login(t, handler, "bob", "bob-Str0ng-Pass-1")
	write := httptest.NewRequest(http.MethodPost, "/api/systems",
		strings.NewReader(`{"system_code":"A","description":"x","enabled":true}`))
	write.Header.Set("Authorization", "Bearer "+bobToken)
	writeResponse := httptest.NewRecorder()
	handler.ServeHTTP(writeResponse, write)
	if writeResponse.Code != http.StatusCreated {
		t.Fatalf("operator could not write systems: %d", writeResponse.Code)
	}

	list := httptest.NewRequest(http.MethodGet, "/api/accounts", nil)
	list.Header.Set("Authorization", "Bearer "+token)
	listResponse := httptest.NewRecorder()
	handler.ServeHTTP(listResponse, list)
	if listResponse.Code != http.StatusOK {
		t.Fatalf("list accounts status=%d", listResponse.Code)
	}
	if !strings.Contains(listResponse.Body.String(), "bob") {
		t.Fatalf("created account missing from list: %s", listResponse.Body.String())
	}
}

func TestAccountUpdateRevokesExistingSessions(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "root", "secret-pw", esb.RoleAdmin, true)
	repo.seedAccount(t, "bob", "secret-pw", esb.RoleViewer, true)
	handler := accountHandler(repo)
	rootToken := login(t, handler, "root", "secret-pw")
	bobToken := login(t, handler, "bob", "secret-pw")

	update := httptest.NewRequest(http.MethodPut, "/api/accounts/2",
		strings.NewReader(`{"username":"bob","display_name":"Bob","role":"admin","enabled":true}`))
	update.Header.Set("Authorization", "Bearer "+rootToken)
	updateResponse := httptest.NewRecorder()
	handler.ServeHTTP(updateResponse, update)
	if updateResponse.Code != http.StatusOK {
		t.Fatalf("update status=%d body=%s", updateResponse.Code, updateResponse.Body.String())
	}

	session := httptest.NewRequest(http.MethodGet, "/api/auth/session", nil)
	session.Header.Set("Authorization", "Bearer "+bobToken)
	sessionResponse := httptest.NewRecorder()
	handler.ServeHTTP(sessionResponse, session)
	if sessionResponse.Code != http.StatusUnauthorized {
		t.Fatalf("session survived a role change: %d", sessionResponse.Code)
	}
}

func TestAccountUpdateKeepsPasswordWhenOmitted(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "root", "secret-pw", esb.RoleAdmin, true)
	repo.seedAccount(t, "bob", "secret-pw", esb.RoleViewer, true)
	handler := accountHandler(repo)
	rootToken := login(t, handler, "root", "secret-pw")

	update := httptest.NewRequest(http.MethodPut, "/api/accounts/2",
		strings.NewReader(`{"username":"bob","display_name":"Bob Two","role":"viewer","enabled":true}`))
	update.Header.Set("Authorization", "Bearer "+rootToken)
	updateResponse := httptest.NewRecorder()
	handler.ServeHTTP(updateResponse, update)
	if updateResponse.Code != http.StatusOK {
		t.Fatalf("update status=%d body=%s", updateResponse.Code, updateResponse.Body.String())
	}

	// The original password still works.
	request := httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(`{"username":"bob","password":"secret-pw"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("password was lost during update: %d body=%s", response.Code, response.Body.String())
	}
}

func TestAccountCreationRejectsInvalidRoleAndMissingPassword(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "root", "secret-pw", esb.RoleAdmin, true)
	handler := accountHandler(repo)
	token := login(t, handler, "root", "secret-pw")

	for _, payload := range []string{
		`{"username":"bob","role":"superuser","enabled":true,"password":"Str0ng-Pass-1"}`,
		`{"username":"","role":"admin","enabled":true,"password":"Str0ng-Pass-1"}`,
		`{"username":"bob","role":"admin","enabled":true}`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/accounts", strings.NewReader(payload))
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Errorf("payload %s accepted: %d", payload, response.Code)
		}
	}
}

func TestRolesEndpointListsBuiltInRoles(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "root", "secret-pw", esb.RoleAdmin, true)
	handler := accountHandler(repo)
	token := login(t, handler, "root", "secret-pw")

	request := httptest.NewRequest(http.MethodGet, "/api/auth/roles", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("roles status=%d", response.Code)
	}
	body := response.Body.String()
	for _, role := range []string{"admin", "operator", "viewer"} {
		if !strings.Contains(body, role) {
			t.Errorf("role %s missing from %s", role, body)
		}
	}
}

func TestStaticTokenKeepsFullAccess(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "alice", "secret-pw", esb.RoleViewer, true)
	handler := NewHandlerWithAccounts(AdminConfig{APIToken: "shared", StrictSSRF: true},
		&mockConfigRepo{}, &mockAuditRepo{}, repo, &mockRetryer{})

	request := httptest.NewRequest(http.MethodPost, "/api/systems",
		strings.NewReader(`{"system_code":"A","description":"x","enabled":true}`))
	request.Header.Set("X-Admin-Token", "shared")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("shared token lost access: %d body=%s", response.Code, response.Body.String())
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestAccountUpdateOmittingEnabledKeepsAccountEnabledAndSignedIn(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "root", "secret-pw", esb.RoleAdmin, true)
	repo.seedAccount(t, "bob", "secret-pw", esb.RoleViewer, true)
	handler := accountHandler(repo)
	rootToken := login(t, handler, "root", "secret-pw")
	bobToken := login(t, handler, "bob", "secret-pw")

	// A partial update that only changes display_name omits enabled.
	update := httptest.NewRequest(http.MethodPut, "/api/accounts/2",
		strings.NewReader(`{"username":"bob","display_name":"Bob Renamed","role":"viewer"}`))
	update.Header.Set("Authorization", "Bearer "+rootToken)
	updateResponse := httptest.NewRecorder()
	handler.ServeHTTP(updateResponse, update)
	if updateResponse.Code != http.StatusOK {
		t.Fatalf("update status=%d body=%s", updateResponse.Code, updateResponse.Body.String())
	}
	var payload accountPayload
	if err := json.Unmarshal(updateResponse.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Enabled {
		t.Fatalf("omitting enabled disabled the account: %+v", payload)
	}
	if payload.DisplayName != "Bob Renamed" {
		t.Fatalf("display_name = %q", payload.DisplayName)
	}
	stored, err := repo.GetAccountByID(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.Enabled {
		t.Fatal("stored account was disabled by a partial update")
	}

	// A cosmetic edit must not revoke existing sessions.
	session := httptest.NewRequest(http.MethodGet, "/api/auth/session", nil)
	session.Header.Set("Authorization", "Bearer "+bobToken)
	sessionResponse := httptest.NewRecorder()
	handler.ServeHTTP(sessionResponse, session)
	if sessionResponse.Code != http.StatusOK {
		t.Fatalf("display_name edit revoked the session: %d body=%s", sessionResponse.Code, sessionResponse.Body.String())
	}
}

func TestAccountUpdateExplicitDisableRevokesSessions(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "root", "secret-pw", esb.RoleAdmin, true)
	repo.seedAccount(t, "bob", "secret-pw", esb.RoleViewer, true)
	handler := accountHandler(repo)
	rootToken := login(t, handler, "root", "secret-pw")
	bobToken := login(t, handler, "bob", "secret-pw")

	update := httptest.NewRequest(http.MethodPut, "/api/accounts/2",
		strings.NewReader(`{"username":"bob","display_name":"Bob","role":"viewer","enabled":false}`))
	update.Header.Set("Authorization", "Bearer "+rootToken)
	updateResponse := httptest.NewRecorder()
	handler.ServeHTTP(updateResponse, update)
	if updateResponse.Code != http.StatusOK {
		t.Fatalf("disable status=%d body=%s", updateResponse.Code, updateResponse.Body.String())
	}
	var payload accountPayload
	if err := json.Unmarshal(updateResponse.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Enabled {
		t.Fatalf("explicit enabled=false was ignored: %+v", payload)
	}

	session := httptest.NewRequest(http.MethodGet, "/api/auth/session", nil)
	session.Header.Set("Authorization", "Bearer "+bobToken)
	sessionResponse := httptest.NewRecorder()
	handler.ServeHTTP(sessionResponse, session)
	if sessionResponse.Code != http.StatusUnauthorized {
		t.Fatalf("session survived disabling the account: %d", sessionResponse.Code)
	}
}

func TestAccountUpdatePasswordChangeRevokesSessions(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "root", "secret-pw", esb.RoleAdmin, true)
	repo.seedAccount(t, "bob", "secret-pw", esb.RoleViewer, true)
	handler := accountHandler(repo)
	rootToken := login(t, handler, "root", "secret-pw")
	bobToken := login(t, handler, "bob", "secret-pw")

	update := httptest.NewRequest(http.MethodPut, "/api/accounts/2",
		strings.NewReader(`{"username":"bob","display_name":"Bob","role":"viewer","password":"bob-New-Str0ng-Pass-1"}`))
	update.Header.Set("Authorization", "Bearer "+rootToken)
	updateResponse := httptest.NewRecorder()
	handler.ServeHTTP(updateResponse, update)
	if updateResponse.Code != http.StatusOK {
		t.Fatalf("password update status=%d body=%s", updateResponse.Code, updateResponse.Body.String())
	}

	session := httptest.NewRequest(http.MethodGet, "/api/auth/session", nil)
	session.Header.Set("Authorization", "Bearer "+bobToken)
	sessionResponse := httptest.NewRecorder()
	handler.ServeHTTP(sessionResponse, session)
	if sessionResponse.Code != http.StatusUnauthorized {
		t.Fatalf("session survived a password change: %d", sessionResponse.Code)
	}
	if newToken := login(t, handler, "bob", "bob-New-Str0ng-Pass-1"); newToken == "" {
		t.Fatal("new password could not sign in")
	}
}

func TestAccountCreationDefaultsEnabledWhenOmitted(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "root", "secret-pw", esb.RoleAdmin, true)
	handler := accountHandler(repo)
	rootToken := login(t, handler, "root", "secret-pw")

	create := httptest.NewRequest(http.MethodPost, "/api/accounts",
		strings.NewReader(`{"username":"carol","display_name":"Carol","role":"viewer","password":"carol-Str0ng-Pass-1"}`))
	create.Header.Set("Authorization", "Bearer "+rootToken)
	createResponse := httptest.NewRecorder()
	handler.ServeHTTP(createResponse, create)
	if createResponse.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", createResponse.Code, createResponse.Body.String())
	}
	var payload accountPayload
	if err := json.Unmarshal(createResponse.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Enabled {
		t.Fatalf("omitting enabled on create disabled the account: %+v", payload)
	}
}

func accountWriteRequest(t *testing.T, handler http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var request *http.Request
	if body == "" {
		request = httptest.NewRequest(method, path, nil)
	} else {
		request = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func assertErrorCode(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("status=%d body=%s, want %d %s", response.Code, response.Body.String(), status, code)
	}
	var payload map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["code"] != code {
		t.Fatalf("code=%q, want %q (body=%s)", payload["code"], code, response.Body.String())
	}
}

func TestLastAdminProtectedFromDelete(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "root", "secret-pw", esb.RoleAdmin, true)
	repo.seedAccount(t, "disabled-admin", "secret-pw", esb.RoleAdmin, false)
	handler := NewHandlerWithAccounts(AdminConfig{APIToken: "shared", StrictSSRF: true},
		&mockConfigRepo{}, &mockAuditRepo{}, repo, &mockRetryer{})

	// A static-token caller has no account, so only the LAST_ADMIN rule
	// applies; a disabled admin does not satisfy the invariant.
	response := accountWriteRequest(t, handler, http.MethodDelete, "/api/accounts/1", "shared", "")
	assertErrorCode(t, response, http.StatusConflict, "LAST_ADMIN")

	root, err := repo.GetAccountByID(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if !root.Enabled || root.Role != esb.RoleAdmin {
		t.Fatalf("last admin was modified: %+v", root)
	}

	// Once a second enabled admin exists the same delete succeeds.
	repo.seedAccount(t, "second-admin", "secret-pw", esb.RoleAdmin, true)
	response = accountWriteRequest(t, handler, http.MethodDelete, "/api/accounts/1", "shared", "")
	if response.Code != http.StatusNoContent {
		t.Fatalf("delete with backup admin status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestLastAdminProtectedFromDisableAndDemotion(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "root", "secret-pw", esb.RoleAdmin, true)
	handler := NewHandlerWithAccounts(AdminConfig{APIToken: "shared", StrictSSRF: true},
		&mockConfigRepo{}, &mockAuditRepo{}, repo, &mockRetryer{})

	disable := accountWriteRequest(t, handler, http.MethodPut, "/api/accounts/1", "shared",
		`{"username":"root","display_name":"Root","role":"admin","enabled":false}`)
	assertErrorCode(t, disable, http.StatusConflict, "LAST_ADMIN")

	demote := accountWriteRequest(t, handler, http.MethodPut, "/api/accounts/1", "shared",
		`{"username":"root","display_name":"Root","role":"operator","enabled":true}`)
	assertErrorCode(t, demote, http.StatusConflict, "LAST_ADMIN")

	root, err := repo.GetAccountByID(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if !root.Enabled || root.Role != esb.RoleAdmin {
		t.Fatalf("last admin was disabled or demoted: %+v", root)
	}

	// With a second enabled admin either operation is allowed.
	repo.seedAccount(t, "backup", "secret-pw", esb.RoleAdmin, true)
	demoteOK := accountWriteRequest(t, handler, http.MethodPut, "/api/accounts/1", "shared",
		`{"username":"root","display_name":"Root","role":"operator","enabled":true}`)
	if demoteOK.Code != http.StatusOK {
		t.Fatalf("demote with backup admin status=%d body=%s", demoteOK.Code, demoteOK.Body.String())
	}
}

// lastAdminRaceRepo simulates a repository whose transactional last-admin
// guard trips after the API pre-check passed, as happens when two updates
// race. It models the SQLiteStore behavior introduced to close the TOCTOU.
type lastAdminRaceRepo struct {
	*memoryAccountRepo
}

func (m *lastAdminRaceRepo) UpdateAccount(_ context.Context, _ *esb.Account) error {
	return esb.ErrLastAdmin
}

func TestUpdateAccountMapsRepoLastAdminErrorToConflict(t *testing.T) {
	repo := &lastAdminRaceRepo{memoryAccountRepo: newMemoryAccountRepo()}
	repo.seedAccount(t, "root", "secret-pw", esb.RoleAdmin, true)
	repo.seedAccount(t, "bob", "secret-pw", esb.RoleAdmin, true)
	handler := NewHandlerWithAccounts(AdminConfig{APIToken: "shared", StrictSSRF: true},
		&mockConfigRepo{}, &mockAuditRepo{}, repo, &mockRetryer{})

	// Two enabled admins pass the API pre-check; the repository-level guard
	// must surface as the same LAST_ADMIN conflict the pre-check produces.
	response := accountWriteRequest(t, handler, http.MethodPut, "/api/accounts/2", "shared",
		`{"username":"bob","display_name":"Bob","role":"viewer","enabled":true}`)
	assertErrorCode(t, response, http.StatusConflict, "LAST_ADMIN")
}

func TestSelfAccountCannotBeDeletedDisabledOrDemoted(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "root", "secret-pw", esb.RoleAdmin, true)
	repo.seedAccount(t, "backup", "secret-pw", esb.RoleAdmin, true)
	handler := accountHandler(repo)
	token := login(t, handler, "root", "secret-pw")

	del := accountWriteRequest(t, handler, http.MethodDelete, "/api/accounts/1", token, "")
	assertErrorCode(t, del, http.StatusConflict, "SELF_ACCOUNT")

	disable := accountWriteRequest(t, handler, http.MethodPut, "/api/accounts/1", token,
		`{"username":"root","display_name":"Root","role":"admin","enabled":false}`)
	assertErrorCode(t, disable, http.StatusConflict, "SELF_ACCOUNT")

	demote := accountWriteRequest(t, handler, http.MethodPut, "/api/accounts/1", token,
		`{"username":"root","display_name":"Root","role":"viewer","enabled":true}`)
	assertErrorCode(t, demote, http.StatusConflict, "SELF_ACCOUNT")

	// Cosmetic edits to the caller's own account remain allowed.
	rename := accountWriteRequest(t, handler, http.MethodPut, "/api/accounts/1", token,
		`{"username":"root","display_name":"Root Renamed","role":"admin"}`)
	if rename.Code != http.StatusOK {
		t.Fatalf("rename self status=%d body=%s", rename.Code, rename.Body.String())
	}
	root, err := repo.GetAccountByID(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if !root.Enabled || root.Role != esb.RoleAdmin || root.DisplayName != "Root Renamed" {
		t.Fatalf("self account changed unexpectedly: %+v", root)
	}
}

func TestAdminCanDemoteAndDisableOtherAdmins(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "root", "secret-pw", esb.RoleAdmin, true)
	repo.seedAccount(t, "bob", "secret-pw", esb.RoleAdmin, true)
	repo.seedAccount(t, "carol", "secret-pw", esb.RoleAdmin, true)
	handler := accountHandler(repo)
	rootToken := login(t, handler, "root", "secret-pw")
	bobToken := login(t, handler, "bob", "secret-pw")

	demote := accountWriteRequest(t, handler, http.MethodPut, "/api/accounts/3", rootToken,
		`{"username":"carol","display_name":"Carol","role":"operator","enabled":true}`)
	if demote.Code != http.StatusOK {
		t.Fatalf("demote other admin status=%d body=%s", demote.Code, demote.Body.String())
	}

	disable := accountWriteRequest(t, handler, http.MethodPut, "/api/accounts/2", rootToken,
		`{"username":"bob","display_name":"Bob","role":"admin","enabled":false}`)
	if disable.Code != http.StatusOK {
		t.Fatalf("disable other admin status=%d body=%s", disable.Code, disable.Body.String())
	}

	// The disabled admin's session is revoked.
	session := accountWriteRequest(t, handler, http.MethodGet, "/api/auth/session", bobToken, "")
	if session.Code != http.StatusUnauthorized {
		t.Fatalf("disabled admin session survived: %d", session.Code)
	}
}

func TestAccountWriteRejectsWeakPasswords(t *testing.T) {
	repo := newMemoryAccountRepo()
	repo.seedAccount(t, "root", "secret-pw", esb.RoleAdmin, true)
	repo.seedAccount(t, "bob", "secret-pw", esb.RoleViewer, true)
	handler := accountHandler(repo)
	token := login(t, handler, "root", "secret-pw")

	for _, secret := range []string{
		"short",
		"password123",
		"qwerty123456",
		"  password123  ",
		strings.Repeat("x", 1025),
	} {
		payload := `{"username":"new-user","display_name":"New","role":"viewer","password":"` + secret + `"}`
		request := httptest.NewRequest(http.MethodPost, "/api/accounts", strings.NewReader(payload))
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Errorf("password %q accepted on create: status=%d body=%s", secret, response.Code, response.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if response.Code == http.StatusBadRequest && body["code"] != "INVALID_PARAM" {
			t.Errorf("password %q rejection code = %q, want INVALID_PARAM", secret, body["code"])
		}
	}
	accounts, err := repo.ListAccounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 2 {
		t.Fatalf("weak-password accounts were created: %+v", accounts)
	}

	// Updates through the API enforce the same policy and leave the old
	// password intact on rejection.
	update := httptest.NewRequest(http.MethodPut, "/api/accounts/2",
		strings.NewReader(`{"username":"bob","display_name":"Bob","role":"viewer","password":"short"}`))
	update.Header.Set("Authorization", "Bearer "+token)
	updateResponse := httptest.NewRecorder()
	handler.ServeHTTP(updateResponse, update)
	if updateResponse.Code != http.StatusBadRequest {
		t.Fatalf("weak password accepted on update: status=%d body=%s", updateResponse.Code, updateResponse.Body.String())
	}
	if weakToken := login(t, handler, "bob", "secret-pw"); weakToken == "" {
		t.Fatal("old password was lost after rejected update")
	}
}
