package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/openesb/forwardmq/pkg/esb"
	"github.com/openesb/forwardmq/pkg/netguard"
	"github.com/openesb/forwardmq/pkg/secretbox"
)

const credentialEncryptionUnavailableMessage = "credential encryption is not configured; set ESB_CREDENTIAL_KEY or ESB_CREDENTIAL_KEYS to a Base64-encoded 32-byte key"

// sensitiveServiceChangeMessage explains why a routing-target or credential
// passthrough change was rejected.
const sensitiveServiceChangeMessage = "routing target and credential passthrough changes require the administrator role"

// credentialHeaderNames lists HTTP header names that carry caller or
// downstream credentials. Routing a service to an attacker-controlled host
// while downstream auth is configured, or forwarding such a caller header
// through PassThroughHeaders, exposes secret material in plaintext, so
// touching either is reserved for the administrator role.
var credentialHeaderNames = map[string]struct{}{
	"authorization":       {},
	"cookie":              {},
	"x-api-key":           {},
	"x-auth-token":        {},
	"x-csrf-token":        {},
	"proxy-authorization": {},
}

// isCredentialHeader reports whether the header name carries credentials.
// Comparison is case-insensitive.
func isCredentialHeader(name string) bool {
	_, ok := credentialHeaderNames[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

// containsCredentialHeader reports whether any configured passthrough header
// carries credentials.
func containsCredentialHeader(headers []string) bool {
	for _, name := range headers {
		if isCredentialHeader(name) {
			return true
		}
	}
	return false
}

// callerIsAdmin reports whether the request comes from an administrator-role
// account or the shared administrative token. It re-authenticates the request
// the same way auditAdmin does; every caller that reaches the service
// mutation branches has already passed requirePermission, so a failure here
// fails closed.
func (h *handler) callerIsAdmin(r *http.Request) bool {
	caller, err := h.authenticate(r)
	if err != nil {
		return false
	}
	return caller.staticToken || caller.role() == esb.RoleAdmin
}

// denySensitiveServiceChange rejects a create or update that would set the
// routing target or introduce a credential-bearing passthrough header without
// the administrator role.
func denySensitiveServiceChange(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, "ACCESS_DENIED", sensitiveServiceChangeMessage)
}

func (h *handler) handleServices(w http.ResponseWriter, r *http.Request) {
	if h.cfgRepo == nil {
		writeError(w, http.StatusServiceUnavailable, "REPOSITORY_UNAVAILABLE", "configuration repository unavailable")
		return
	}
	id, isCollection := parseResourceID(r.URL.Path, "/api/services")
	switch {
	case r.Method == http.MethodGet && isCollection:
		var systemID int64
		if raw := r.URL.Query().Get("system_id"); raw != "" {
			parsed, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || parsed < 1 {
				writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid system_id")
				return
			}
			systemID = parsed
		}
		items, err := h.cfgRepo.ListServices(r.Context(), systemID)
		if err != nil {
			mapRepoError(w, err)
			return
		}
		views := make([]serviceView, 0, len(items))
		for _, item := range items {
			views = append(views, newServiceView(item))
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": views})
	case r.Method == http.MethodPost && isCollection:
		var input serviceInput
		if err := decodeJSON(r, &input); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid service")
			return
		}
		input.normalize()
		// Creating a service always establishes its routing target, and any
		// credential-bearing passthrough header exposes caller credentials.
		// Both are administrator-only decisions.
		if !h.callerIsAdmin(r) &&
			(input.TargetURL != "" || containsCredentialHeader(input.PassThroughHeaders)) {
			denySensitiveServiceChange(w)
			return
		}
		if !h.validService(*h.serviceFromInput(&input, nil)) {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid service")
			return
		}
		service, err := h.buildService(&input, nil)
		if err != nil {
			h.writeCredentialError(w, err)
			return
		}
		if err := h.cfgRepo.CreateService(r.Context(), service); err != nil {
			mapRepoError(w, err)
			return
		}
		h.auditAdmin(r, "service.create", "service", strconv.FormatInt(service.ID, 10),
			fmt.Sprintf("system_id=%d service_id=%s target_url=%s auth_type=%s enabled=%t credential_passthrough=%t",
				service.SystemID, service.ServiceID, service.TargetURL, service.AuthType, service.Enabled,
				containsCredentialHeader(service.PassThroughHeaders)))
		writeJSON(w, http.StatusCreated, newServiceView(*service))
	case r.Method == http.MethodPut && !isCollection:
		var input serviceInput
		if err := decodeJSON(r, &input); err != nil || id < 1 {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid service")
			return
		}
		input.normalize()
		existing, err := h.cfgRepo.GetServiceByID(r.Context(), id)
		if err != nil && !errors.Is(err, esb.ErrNotFound) {
			mapRepoError(w, err)
			return
		}
		// Only a routing-target change (a normalized target different from
		// the stored one) or a newly introduced credential-bearing
		// passthrough header is administrator-only; resubmitting the stored
		// values alongside renames, timeouts and enable toggles stays open
		// to operators.
		targetChanged := input.TargetURL != "" &&
			(existing == nil || input.TargetURL != existing.TargetURL)
		credentialAdded := containsCredentialHeader(input.PassThroughHeaders) &&
			(existing == nil || !containsCredentialHeader(existing.PassThroughHeaders))
		if !h.callerIsAdmin(r) && (targetChanged || credentialAdded) {
			denySensitiveServiceChange(w)
			return
		}
		if !h.validService(*h.serviceFromInput(&input, existing)) {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid service")
			return
		}
		service, buildErr := h.buildService(&input, existing)
		if buildErr != nil {
			h.writeCredentialError(w, buildErr)
			return
		}
		service.ID = id
		if err := h.cfgRepo.UpdateService(r.Context(), service); err != nil {
			mapRepoError(w, err)
			return
		}
		// Record the routing-target transition (old -> new) so a reroute of
		// a credential-bearing service is traceable in the audit trail. An
		// unchanged target is logged as the stored value only. Passthrough
		// headers are reduced to a boolean — header values and downstream
		// credentials never enter the audit detail.
		targetDetail := service.TargetURL
		if existing != nil && existing.TargetURL != service.TargetURL {
			targetDetail = fmt.Sprintf("%s -> %s", existing.TargetURL, service.TargetURL)
		}
		h.auditAdmin(r, "service.update", "service", strconv.FormatInt(service.ID, 10),
			fmt.Sprintf("system_id=%d service_id=%s target_url=%s auth_type=%s enabled=%t credential_passthrough=%t",
				service.SystemID, service.ServiceID, targetDetail, service.AuthType, service.Enabled,
				containsCredentialHeader(service.PassThroughHeaders)))
		writeJSON(w, http.StatusOK, newServiceView(*service))
	case r.Method == http.MethodDelete && !isCollection:
		if id < 1 {
			writeError(w, http.StatusBadRequest, "INVALID_PARAM", "invalid service id")
			return
		}
		if err := h.cfgRepo.DeleteService(r.Context(), id); err != nil {
			mapRepoError(w, err)
			return
		}
		h.auditAdmin(r, "service.delete", "service", strconv.FormatInt(id, 10), "")
		w.WriteHeader(http.StatusNoContent)
	default:
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
	}
}

// serviceFromInput builds the unsealed service candidate used for field
// validation. A nil existing record (service not found on PUT) is allowed;
// otherwise ID, CreatedAt and the stored ciphertext are preserved.
func (h *handler) serviceFromInput(input *serviceInput, existing *esb.Service) *esb.Service {
	service := &esb.Service{
		SystemID:           input.SystemID,
		ServiceID:          input.ServiceID,
		ServiceName:        input.ServiceName,
		Description:        input.Description,
		TargetURL:          input.TargetURL,
		HTTPMethod:         input.HTTPMethod,
		TimeoutMS:          input.TimeoutMS,
		TransformRuleJSON:  input.TransformRuleJSON,
		PassThroughHeaders: input.PassThroughHeaders,
		AuthType:           input.AuthType,
		AuthUsername:       input.AuthUsername,
		AuthHeaderName:     input.AuthHeaderName,
		Enabled:            input.Enabled,
		AllowPrivateTarget: input.AllowPrivateTarget,
	}
	if existing != nil {
		service.ID = existing.ID
		service.CreatedAt = existing.CreatedAt
		service.AuthCredential = existing.AuthCredential
	}
	// The unsealed candidate carries the submitted credential so that
	// validAuthFields can check auth-type requirements before sealing.
	// buildService replaces it with the sealed value before persistence.
	if credential := strings.TrimSpace(input.AuthCredential); credential != "" {
		service.AuthCredential = credential
	}
	return service
}

// buildService converts an administrative payload into a persistable
// service. The upstream credential is encrypted before it reaches the
// repository; an empty credential keeps the stored one untouched.
func (h *handler) buildService(input *serviceInput, existing *esb.Service) (*esb.Service, error) {
	service := h.serviceFromInput(input, existing)
	credential := strings.TrimSpace(input.AuthCredential)
	if credential != "" {
		sealed, err := h.sealer.Seal(credential)
		if err != nil {
			return nil, err
		}
		service.AuthCredential = sealed
	}
	return service, nil
}

// writeCredentialError distinguishes a missing credential encryption
// configuration from other sealing failures without leaking keys or
// ciphertext.
func (h *handler) writeCredentialError(w http.ResponseWriter, err error) {
	if h.sealer == nil || errors.Is(err, secretbox.ErrEncryptionNotConfigured) {
		writeError(w, http.StatusServiceUnavailable, "CREDENTIAL_ENCRYPTION_UNAVAILABLE",
			credentialEncryptionUnavailableMessage)
		return
	}
	slog.Default().Error("credential encryption failed", "error", err)
	writeError(w, http.StatusInternalServerError, "INTERNAL", "could not encrypt credential")
}
func (h *handler) validService(service esb.Service) bool {
	if service.SystemID < 1 || strings.TrimSpace(service.ServiceID) == "" ||
		len(service.ServiceID) > 128 || len(service.ServiceName) > 255 ||
		len(service.Description) > 4096 ||
		utf8.RuneCountInString(service.TargetURL) > 2048 ||
		service.TimeoutMS < 1 || service.TimeoutMS > 300000 {
		return false
	}
	switch strings.ToUpper(service.HTTPMethod) {
	case "GET", "POST", "PUT", "DELETE", "PATCH":
	default:
		return false
	}
	if !validAuthType(service.AuthType) {
		return false
	}
	if !validPassThroughHeaders(service.PassThroughHeaders) {
		return false
	}
	if !validAuthFields(service) {
		return false
	}
	u, err := url.Parse(service.TargetURL)
	if err != nil || u.User != nil || u.Hostname() == "" ||
		(u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	// Share the data plane's host/IP policy so an admin can only save a
	// target the proxy would accept at runtime. This baseline check always
	// runs: ESB_STRICT_SSRF=false only disables the dial-layer deep
	// validation, never the hostname blacklist or the public-IP rule.
	if err := netguard.ValidateHost(u.Hostname(), service.AllowPrivateTarget); err != nil {
		return false
	}
	if strings.TrimSpace(service.TransformRuleJSON) != "" {
		var value struct {
			RequestMap  map[string]string `json:"request_map"`
			ResponseMap map[string]string `json:"response_map"`
		}
		decoder := json.NewDecoder(strings.NewReader(service.TransformRuleJSON))
		decoder.DisallowUnknownFields()
		err := decoder.Decode(&value)
		var extra any
		if err == nil {
			if trailingErr := decoder.Decode(&extra); trailingErr != io.EOF {
				err = trailingErr
				if err == nil {
					err = strconv.ErrSyntax
				}
			}
		}
		if err != nil ||
			(len(value.RequestMap) == 0 && len(value.ResponseMap) == 0) ||
			hasTransformSourcePrefixConflict(value.RequestMap) ||
			hasTransformSourcePrefixConflict(value.ResponseMap) {
			return false
		}
	}
	return true
}

// hasTransformSourcePrefixConflict reports whether one mapping source path is
// a dotted prefix of another (for example "a" and "a.b"). transformJSON
// processes sources in sorted order and removes a mapped parent subtree, so a
// nested source would otherwise be silently dropped.
func hasTransformSourcePrefixConflict(mappings map[string]string) bool {
	for source := range mappings {
		parts := strings.Split(source, ".")
		for i := 1; i < len(parts); i++ {
			if _, exists := mappings[strings.Join(parts[:i], ".")]; exists {
				return true
			}
		}
	}
	return false
}
