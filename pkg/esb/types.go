package esb

type System struct {
	ID          int64  `json:"id"`
	SystemCode  string `json:"system_code"`
	SystemName  string `json:"system_name"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
}

type Service struct {
	ID                 int64  `json:"id"`
	SystemID           int64  `json:"system_id"`
	ServiceID          string `json:"service_id"`
	ServiceName        string `json:"service_name"`
	TargetURL          string `json:"target_url"`
	HTTPMethod         string `json:"http_method"`
	TimeoutMS          int    `json:"timeout_ms"`
	TransformRuleJSON  string `json:"transform_rule_json"`
	Enabled            bool   `json:"enabled"`
	AllowPrivateTarget bool   `json:"allow_private_target"`
	CreatedAt          int64  `json:"created_at"`
	UpdatedAt          int64  `json:"updated_at"`
}

type CallLog struct {
	ID               int64               `json:"id"`
	RequestID        string              `json:"request_id"`
	SystemName       string              `json:"system_name"`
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
	SystemName string
	ServiceID  string
	RequestID  string
	ESBStatus  string
	Page       int
	PageSize   int
}
