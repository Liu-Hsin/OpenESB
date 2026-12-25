package admin

import (
	"strings"

	"github.com/openesb/forwardmq/pkg/esb"
)

// Downstream authentication types supported by the bus.
const (
	AuthTypeNone         = "none"
	AuthTypeBearer       = "bearer"
	AuthTypeBasic        = "basic"
	AuthTypeAPIKey       = "api_key"
	AuthTypeCustomHeader = "custom_header"
)

// serviceInput is the administrative payload for creating or updating a
// service. It is intentionally separate from esb.Service so that the
// upstream credential can be accepted on the way in while never being
// echoed back on the way out.
type serviceInput struct {
	SystemID           int64    `json:"system_id"`
	ServiceID          string   `json:"service_id"`
	ServiceName        string   `json:"service_name"`
	Description        string   `json:"description"`
	TargetURL          string   `json:"target_url"`
	HTTPMethod         string   `json:"http_method"`
	TimeoutMS          int      `json:"timeout_ms"`
	TransformRuleJSON  string   `json:"transform_rule_json"`
	PassThroughHeaders []string `json:"pass_through_headers"`
	AuthType           string   `json:"auth_type"`
	AuthUsername       string   `json:"auth_username"`
	AuthHeaderName     string   `json:"auth_header_name"`
	AuthCredential     string   `json:"auth_credential"`
	Enabled            bool     `json:"enabled"`
	AllowPrivateTarget bool     `json:"allow_private_target"`
}

// serviceView is the administrative representation of a service. The
// credential is reduced to a masked placeholder so that a secret never
// travels back to the browser.
type serviceView struct {
	ID                 int64    `json:"id"`
	SystemID           int64    `json:"system_id"`
	ServiceID          string   `json:"service_id"`
	ServiceName        string   `json:"service_name"`
	Description        string   `json:"description"`
	TargetURL          string   `json:"target_url"`
	HTTPMethod         string   `json:"http_method"`
	TimeoutMS          int      `json:"timeout_ms"`
	TransformRuleJSON  string   `json:"transform_rule_json"`
	PassThroughHeaders []string `json:"pass_through_headers"`
	AuthType           string   `json:"auth_type"`
	AuthUsername       string   `json:"auth_username"`
	AuthHeaderName     string   `json:"auth_header_name"`
	AuthCredentialSet  bool     `json:"auth_credential_set"`
	AuthCredentialMask string   `json:"auth_credential_mask"`
	Enabled            bool     `json:"enabled"`
	AllowPrivateTarget bool     `json:"allow_private_target"`
	CreatedAt          int64    `json:"created_at"`
	UpdatedAt          int64    `json:"updated_at"`
}

func newServiceView(service esb.Service) serviceView {
	view := serviceView{
		ID:                 service.ID,
		SystemID:           service.SystemID,
		ServiceID:          service.ServiceID,
		ServiceName:        service.ServiceName,
		Description:        service.Description,
		TargetURL:          service.TargetURL,
		HTTPMethod:         service.HTTPMethod,
		TimeoutMS:          service.TimeoutMS,
		TransformRuleJSON:  service.TransformRuleJSON,
		PassThroughHeaders: service.PassThroughHeaders,
		AuthType:           service.AuthType,
		AuthUsername:       service.AuthUsername,
		AuthHeaderName:     service.AuthHeaderName,
		AuthCredentialSet:  strings.TrimSpace(service.AuthCredential) != "",
		Enabled:            service.Enabled,
		AllowPrivateTarget: service.AllowPrivateTarget,
		CreatedAt:          service.CreatedAt,
		UpdatedAt:          service.UpdatedAt,
	}
	if view.PassThroughHeaders == nil {
		view.PassThroughHeaders = []string{}
	}
	if view.AuthType == "" {
		view.AuthType = AuthTypeNone
	}
	view.AuthCredentialMask = maskCredential(service.AuthCredential)
	return view
}

// maskCredential renders a secret as a short placeholder that reveals
// nothing beyond the fact that one is configured.
func maskCredential(credential string) string {
	trimmed := strings.TrimSpace(credential)
	if trimmed == "" {
		return ""
	}
	return "********"
} // normalize applies defaults to an incoming payload.
func (input *serviceInput) normalize() {
	input.ServiceID = strings.TrimSpace(input.ServiceID)
	input.ServiceName = strings.TrimSpace(input.ServiceName)
	input.Description = strings.TrimSpace(input.Description)
	input.TargetURL = strings.TrimSpace(input.TargetURL)
	input.HTTPMethod = strings.ToUpper(strings.TrimSpace(input.HTTPMethod))
	input.TransformRuleJSON = strings.TrimSpace(input.TransformRuleJSON)
	input.AuthType = strings.ToLower(strings.TrimSpace(input.AuthType))
	input.AuthUsername = strings.TrimSpace(input.AuthUsername)
	input.AuthHeaderName = strings.TrimSpace(input.AuthHeaderName)
	if input.AuthType == "" {
		input.AuthType = AuthTypeNone
	}
	if input.PassThroughHeaders == nil {
		input.PassThroughHeaders = []string{}
	}
	cleaned := make([]string, 0, len(input.PassThroughHeaders))
	seen := make(map[string]bool, len(input.PassThroughHeaders))
	for _, name := range input.PassThroughHeaders {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if seen[lower] {
			continue
		}
		seen[lower] = true
		cleaned = append(cleaned, trimmed)
	}
	input.PassThroughHeaders = cleaned
}

// validAuthType reports whether the downstream authentication type is one
// the bus knows how to apply. An empty type means no downstream
// authentication, which mirrors the storage default.
func validAuthType(authType string) bool {
	switch strings.ToLower(strings.TrimSpace(authType)) {
	case "", AuthTypeNone, AuthTypeBearer, AuthTypeBasic, AuthTypeAPIKey, AuthTypeCustomHeader:
		return true
	default:
		return false
	}
}

// validAuthFields checks the combination of authentication type and its
// companion fields. Each type needs a different set of values to be
// meaningful.
func validAuthFields(service esb.Service) bool {
	switch strings.ToLower(strings.TrimSpace(service.AuthType)) {
	case "", AuthTypeNone:
		return true
	case AuthTypeBearer:
		return strings.TrimSpace(service.AuthCredential) != ""
	case AuthTypeBasic:
		return strings.TrimSpace(service.AuthUsername) != "" &&
			strings.TrimSpace(service.AuthCredential) != ""
	case AuthTypeAPIKey, AuthTypeCustomHeader:
		return validHeaderName(service.AuthHeaderName) &&
			strings.TrimSpace(service.AuthCredential) != ""
	default:
		return false
	}
}

// validPassThroughHeaders rejects header names the bus reserves for its own
// bookkeeping, since forwarding them would let a caller forge audit data.
func validPassThroughHeaders(headers []string) bool {
	for _, name := range headers {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" || len(trimmed) > 128 {
			return false
		}
		if !validHeaderName(trimmed) {
			return false
		}
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "x-esb-") {
			return false
		}
		switch lower {
		case "host", "content-length", "connection", "proxy-connection",
			"proxy-authorization", "proxy-authenticate", "keep-alive",
			"transfer-encoding", "upgrade", "te", "trailer":
			return false
		}
	}
	return true
}

// validHeaderName checks that a value is a syntactically valid HTTP field
// name.
func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for _, char := range name {
		if char <= 32 || char >= 127 {
			return false
		}
		switch char {
		case '(', ')', ',', '/', ':', ';', '<', '=', '>', '?', '@',
			'[', '\\', ']', '{', '}', '"':
			return false
		}
	}
	return true
}
