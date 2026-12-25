package esb

// System describes a registered calling system.
//
// SystemCode is the 系统 identifier. It is used both in the unified entry
// path (/Esb/Service/{system_code}) and as the expected value of the
// X-ESB-System-Name request header, so it must stay unique.
//
// Description is an optional free-form note that carries no routing meaning.
type System struct {
	ID          int64  `json:"id"`
	SystemCode  string `json:"system_code"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
}

// Service describes a routing entry that maps one service identifier of a
// system onto an upstream endpoint.
//
// PassThroughHeaders optionally narrows the inbound request headers that are
// forwarded upstream. An empty list keeps the process-wide default.
//
// AuthType selects how the bus authenticates itself against the upstream:
// none, bearer, basic, api_key or custom_header. AuthCredential stores the
// encrypted secret and is never exposed through the administrative API.
type Service struct {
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
	AuthCredential     string   `json:"-"`
	Enabled            bool     `json:"enabled"`
	AllowPrivateTarget bool     `json:"allow_private_target"`
	CreatedAt          int64    `json:"created_at"`
	UpdatedAt          int64    `json:"updated_at"`
}

// CallLog is one audited forwarding attempt.
//
// SystemCode records the 系统 identifier that carried the call. The physical
// audit column keeps its historical name for schema compatibility.
type CallLog struct {
	ID               int64               `json:"id"`
	RequestID        string              `json:"request_id"`
	SystemCode       string              `json:"system_code"`
	ServiceID        string              `json:"service_id"`
	SrcPath          string              `json:"src_path"`
	TargetURL        string              `json:"target_url"`
	HTTPMethod       string              `json:"http_method"`
	ReqHeaders       map[string]string   `json:"req_headers_json"`
	ReqParams        map[string][]string `json:"req_params_json"`
	ReqBody          string              `json:"req_body"`
	RespHeaders      map[string]string   `json:"resp_headers_json"`
	RespStatus       int                 `json:"resp_status"`
	RespBody         string              `json:"resp_body"`
	ESBStatus        string              `json:"esb_status"`
	DurationMS       int64               `json:"duration_ms"`
	ErrorMsg         string              `json:"error_msg"`
	RetryOfRequestID string              `json:"retry_of_request_id"`
	AttemptNo        int                 `json:"attempt_no"`
	CreatedAt        int64               `json:"created_at"`
}

type LogQuery struct {
	StartTime  int64
	EndTime    int64
	SystemCode string
	ServiceID  string
	RequestID  string
	ESBStatus  string
	Page       int
	PageSize   int
}
