package contract

type Message struct {
	ID             string            `json:"id"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
	Partition      int32             `json:"partition"`
	Offset         int64             `json:"offset"`
	TargetURL      string            `json:"target_url"`
	Method         string            `json:"method"`
	Headers        map[string]string `json:"headers,omitempty"`
	Body           []byte            `json:"body,omitempty"`
	CreatedAt      int64             `json:"created_at"`
	Attempt        int32             `json:"attempt"`
	NextRetryAt    int64             `json:"next_retry_at"`
	MaxAttempts    int32             `json:"max_attempts"`
}
