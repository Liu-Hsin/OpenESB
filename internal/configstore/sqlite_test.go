package configstore

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/openesb/forwardmq/pkg/esb"
)

func TestSQLiteCRUDAndConstraints(t *testing.T) {
	store, err := NewSQLite(SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	system := &esb.System{SystemCode: "A", Description: "A-System", Enabled: true}
	if err := store.CreateSystem(ctx, system); err != nil {
		t.Fatal(err)
	}
	if system.ID == 0 || system.CreatedAt == 0 {
		t.Fatalf("system metadata was not assigned: %+v", system)
	}
	found, err := store.GetSystemByCode(ctx, "A")
	if err != nil || found.ID != system.ID {
		t.Fatalf("GetSystemByCode = %+v, %v", found, err)
	}
	if err := store.CreateSystem(ctx, &esb.System{SystemCode: "A", Description: "duplicate"}); !errors.Is(err, esb.ErrDuplicate) {
		t.Fatalf("duplicate system error = %v", err)
	}

	service := &esb.Service{
		SystemID: system.ID, ServiceID: "SVC-1", ServiceName: "Create",
		TargetURL: "https://api.example.test/create", HTTPMethod: "POST",
		TimeoutMS: 1000, Enabled: true, AllowPrivateTarget: true,
	}
	if err := store.CreateService(ctx, service); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetService(ctx, system.ID, service.ServiceID)
	if err != nil || got.ID != service.ID || !got.Enabled || !got.AllowPrivateTarget {
		t.Fatalf("GetService = %+v, %v", got, err)
	}
	if err := store.DeleteSystem(ctx, system.ID); !errors.Is(err, esb.ErrSystemHasServices) {
		t.Fatalf("delete system with service error = %v", err)
	}
	if err := store.CreateService(ctx, &esb.Service{
		SystemID: system.ID, ServiceID: service.ServiceID,
		TargetURL: "https://other.example.test", HTTPMethod: "GET", TimeoutMS: 1000,
	}); !errors.Is(err, esb.ErrDuplicate) {
		t.Fatalf("duplicate service error = %v", err)
	}
	service.Enabled = false
	service.AllowPrivateTarget = false
	if err := store.UpdateService(ctx, service); err != nil {
		t.Fatal(err)
	}
	services, err := store.ListServices(ctx, system.ID)
	if err != nil || len(services) != 1 || services[0].Enabled || services[0].AllowPrivateTarget {
		t.Fatalf("ListServices = %+v, %v", services, err)
	}
	if err := store.DeleteService(ctx, service.ID); err != nil {
		t.Fatal(err)
	}
	system.Description = "updated"
	if err := store.UpdateSystem(ctx, system); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteSystem(ctx, system.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetSystemByCode(ctx, "A"); !errors.Is(err, esb.ErrNotFound) {
		t.Fatalf("deleted system lookup error = %v", err)
	}
}

func TestSQLiteMigratesPrivateTargetPermissionWithDefaultDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	legacyDB, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacyDB.Exec(`
		CREATE TABLE sys_system (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			system_code TEXT NOT NULL UNIQUE,
			system_name TEXT NOT NULL UNIQUE,
			description TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);
		CREATE TABLE sys_service (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			system_id INTEGER NOT NULL REFERENCES sys_system(id) ON DELETE RESTRICT,
			service_id TEXT NOT NULL,
			service_name TEXT NOT NULL DEFAULT '',
			target_url TEXT NOT NULL,
			http_method TEXT NOT NULL DEFAULT 'POST',
			timeout_ms INTEGER NOT NULL DEFAULT 10000,
			transform_rule_json TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			UNIQUE (system_id, service_id)
		);
		INSERT INTO sys_system (id, system_code, system_name, created_at, updated_at)
			VALUES (1, 'A', 'A-System', 1, 1);
		INSERT INTO sys_service (id, system_id, service_id, target_url, created_at, updated_at)
			VALUES (1, 1, 'SVC-1', 'https://api.example.test/resource', 1, 1);
	`)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := NewSQLite(SQLiteConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service, err := store.GetService(context.Background(), 1, "SVC-1")
	if err != nil {
		t.Fatal(err)
	}
	if service.AllowPrivateTarget {
		t.Fatal("legacy service received private-target permission during migration")
	}
}

func TestSQLiteMigratesLegacySystemNameIntoDescription(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-system.db")
	legacyDB, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacyDB.Exec(`
		CREATE TABLE sys_system (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			system_code TEXT NOT NULL UNIQUE,
			system_name TEXT NOT NULL UNIQUE,
			description TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);
		INSERT INTO sys_system (id, system_code, system_name, description, enabled, created_at, updated_at)
			VALUES (1, 'A', 'A-System', 'existing note', 1, 1, 1),
			       (2, 'B', 'B-System', '', 1, 1, 1);
	`)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := NewSQLite(SQLiteConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	systems, err := store.ListSystems(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(systems) != 2 {
		t.Fatalf("migrated systems = %d, want 2", len(systems))
	}
	byCode := map[string]esb.System{}
	for _, item := range systems {
		byCode[item.SystemCode] = item
	}
	if got := byCode["A"].Description; got != "existing note" {
		t.Fatalf("existing description was overwritten: %q", got)
	}
	if got := byCode["B"].Description; got != "B-System" {
		t.Fatalf("legacy system name was not migrated into description: %q", got)
	}

	// The migrated database must still accept new systems and keep the
	// identifier unique.
	if err := store.CreateSystem(ctx, &esb.System{SystemCode: "C", Description: "third"}); err != nil {
		t.Fatalf("create system after migration = %v", err)
	}
	if err := store.CreateSystem(ctx, &esb.System{SystemCode: "C", Description: "duplicate"}); !errors.Is(err, esb.ErrDuplicate) {
		t.Fatalf("duplicate system after migration = %v", err)
	}
}

func TestSQLiteMigratesLegacyServiceColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-service.db")
	legacyDB, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacyDB.Exec(`
		CREATE TABLE sys_system (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			system_code TEXT NOT NULL UNIQUE,
			description TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);
		CREATE TABLE sys_service (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			system_id INTEGER NOT NULL REFERENCES sys_system(id) ON DELETE RESTRICT,
			service_id TEXT NOT NULL,
			service_name TEXT NOT NULL DEFAULT '',
			target_url TEXT NOT NULL,
			http_method TEXT NOT NULL DEFAULT 'POST',
			timeout_ms INTEGER NOT NULL DEFAULT 10000,
			transform_rule_json TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			UNIQUE (system_id, service_id)
		);
		INSERT INTO sys_system (id, system_code, description, enabled, created_at, updated_at)
			VALUES (1, 'A', 'system A', 1, 1, 1);
		INSERT INTO sys_service (id, system_id, service_id, target_url, created_at, updated_at)
			VALUES (1, 1, 'SVC-1', 'https://api.example.test/resource', 1, 1);
	`)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := NewSQLite(SQLiteConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service, err := store.GetService(context.Background(), 1, "SVC-1")
	if err != nil {
		t.Fatal(err)
	}
	if service.AllowPrivateTarget {
		t.Fatal("legacy service received private-target permission during migration")
	}
	if service.AuthType != "none" {
		t.Fatalf("legacy service auth type = %q, want none", service.AuthType)
	}
	if len(service.PassThroughHeaders) != 0 {
		t.Fatalf("legacy service pass-through headers = %v, want empty", service.PassThroughHeaders)
	}
}

func TestSQLiteStoresServiceExtensionFields(t *testing.T) {
	store, err := NewSQLite(SQLiteConfig{Path: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	system := &esb.System{SystemCode: "A", Description: "system A", Enabled: true}
	if err := store.CreateSystem(ctx, system); err != nil {
		t.Fatal(err)
	}
	service := &esb.Service{
		SystemID: system.ID, ServiceID: "SVC-1", ServiceName: "Create",
		Description: "creates an order", TargetURL: "https://api.example.test/create",
		HTTPMethod: "POST", TimeoutMS: 1000, Enabled: true,
		PassThroughHeaders: []string{"X-Tenant", "X-Trace"},
		AuthType:           "bearer", AuthUsername: "svc", AuthHeaderName: "X-Api-Key",
		AuthCredential: "cipher-text",
	}
	if err := store.CreateService(ctx, service); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetService(ctx, system.ID, "SVC-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Description != "creates an order" {
		t.Fatalf("service description = %q", got.Description)
	}
	if len(got.PassThroughHeaders) != 2 || got.PassThroughHeaders[0] != "X-Tenant" {
		t.Fatalf("service pass-through headers = %v", got.PassThroughHeaders)
	}
	if got.AuthType != "bearer" || got.AuthUsername != "svc" || got.AuthHeaderName != "X-Api-Key" {
		t.Fatalf("service auth fields = %+v", got)
	}
	if got.AuthCredential != "cipher-text" {
		t.Fatalf("service credential = %q", got.AuthCredential)
	}
}

func TestSQLiteListServicesCanListAll(t *testing.T) {
	store, err := NewSQLite(SQLiteConfig{Path: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	for _, code := range []string{"A", "B"} {
		system := &esb.System{SystemCode: code, Description: code, Enabled: true}
		if err := store.CreateSystem(ctx, system); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateService(ctx, &esb.Service{
			SystemID: system.ID, ServiceID: "SVC", TargetURL: "https://api.example.test",
			HTTPMethod: "POST", TimeoutMS: 1000,
		}); err != nil {
			t.Fatal(err)
		}
	}
	items, err := store.ListServices(ctx, 0)
	if err != nil || len(items) != 2 {
		t.Fatalf("ListServices(all) = %d, %v", len(items), err)
	}
}
