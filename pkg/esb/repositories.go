package esb

import (
	"context"
	"errors"
)

var (
	ErrDuplicate         = errors.New("duplicate record")
	ErrNotFound          = errors.New("record not found")
	ErrSystemHasServices = errors.New("system has services")
	// ErrLastAdmin reports an update that would disable or demote the only
	// enabled administrator account. Account repositories must enforce the
	// guard inside the same transaction as the write so concurrent updates
	// can never leave the installation without an enabled administrator.
	ErrLastAdmin = errors.New("cannot remove the last enabled administrator")
)

type ConfigRepo interface {
	GetSystemByCode(ctx context.Context, code string) (*System, error)
	GetService(ctx context.Context, systemID int64, serviceID string) (*Service, error)
	GetServiceByID(ctx context.Context, id int64) (*Service, error)
	ListSystems(ctx context.Context) ([]System, error)
	CreateSystem(ctx context.Context, s *System) error
	UpdateSystem(ctx context.Context, s *System) error
	DeleteSystem(ctx context.Context, id int64) error
	ListServices(ctx context.Context, systemID int64) ([]Service, error)
	CreateService(ctx context.Context, s *Service) error
	UpdateService(ctx context.Context, s *Service) error
	DeleteService(ctx context.Context, id int64) error
}

type AuditRepo interface {
	Insert(ctx context.Context, log *CallLog) (int64, error)
	GetByID(ctx context.Context, id int64) (*CallLog, error)
	// ExistsSuccessfulRequest reports whether the (system_code, request_id)
	// pair already completed with esb_status OK. Scoping by system_code keeps
	// replay protection per calling system, mirroring RequestClaimer.
	ExistsSuccessfulRequest(ctx context.Context, systemCode, requestID string) (bool, error)
	Query(ctx context.Context, q LogQuery) ([]CallLog, int64, error)
}

// RequestClaimer is an optional capability implemented by audit repositories
// backed by a unique (system_code, request_id) claim table. ClaimRequest
// atomically reserves a request before forwarding; a false result means this
// system/request_id pair has already been claimed. CompleteRequest marks a
// successful forward, while ReleaseRequest removes a failed claim so the caller
// may retry the same request_id manually.
type RequestClaimer interface {
	ClaimRequest(ctx context.Context, systemCode, requestID string) (bool, error)
	CompleteRequest(ctx context.Context, systemCode, requestID, status string) error
	ReleaseRequest(ctx context.Context, systemCode, requestID string) error
}

// AccountRepo stores administrator accounts and their login sessions.
type AccountRepo interface {
	GetAccountByID(ctx context.Context, id int64) (*Account, error)
	GetAccountByUsername(ctx context.Context, username string) (*Account, error)
	ListAccounts(ctx context.Context) ([]Account, error)
	CreateAccount(ctx context.Context, account *Account) error
	UpdateAccount(ctx context.Context, account *Account) error
	DeleteAccount(ctx context.Context, id int64) error
	CreateSession(ctx context.Context, session *Session) error
	GetSession(ctx context.Context, token string) (*Session, error)
	DeleteSession(ctx context.Context, token string) error
	DeleteSessionsForAccount(ctx context.Context, accountID int64) error
	PurgeExpiredSessions(ctx context.Context, now int64) error
}
