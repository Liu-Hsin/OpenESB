package esb

import (
	"context"
	"errors"
)

var (
	ErrDuplicate         = errors.New("duplicate record")
	ErrNotFound          = errors.New("record not found")
	ErrSystemHasServices = errors.New("system has services")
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
	ExistsSuccessfulRequest(ctx context.Context, requestID string) (bool, error)
	Query(ctx context.Context, q LogQuery) ([]CallLog, int64, error)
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
