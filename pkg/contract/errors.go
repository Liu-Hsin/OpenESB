package contract

import "errors"

const (
	CodeOK            = 0
	CodeInvalidParam  = 40001
	CodeUnauthorized  = 40101
	CodeRateLimited   = 42901
	CodeQueueFull     = 42902
	CodeInternal      = 50001
)

var (
	ErrInvalidParam = errors.New("invalid parameter")
	ErrUnauthorized = errors.New("unauthorized")
	ErrRateLimited  = errors.New("rate limited")
	ErrQueueFull    = errors.New("queue full")
	ErrStorage      = errors.New("storage error")
	ErrNotReady     = errors.New("store not ready")
)
