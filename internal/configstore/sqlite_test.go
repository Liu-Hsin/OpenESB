package configstore

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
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

func createLegacySystemDatabase(t *testing.T, path, schema, rows string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schema + ";" + rows); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

const legacySystemSchema = `CREATE TABLE sys_system (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	system_code TEXT NOT NULL UNIQUE,
	system_name TEXT NOT NULL UNIQUE,
	description TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
)`

func TestSQLiteSystemMigrationCreatesBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-system.db")
	createLegacySystemDatabase(t, path, legacySystemSchema, `
		INSERT INTO sys_system (id, system_code, system_name, description, enabled, created_at, updated_at)
			VALUES (1, 'A', 'A-System', 'existing note', 1, 1, 1)`)

	store, err := NewSQLite(SQLiteConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	backupPath := path + ".pre-migration.bak"
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("pre-migration backup missing: %v", err)
	}
	backup, err := sql.Open("sqlite", backupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	var legacyName string
	if err := backup.QueryRow(`SELECT system_name FROM sys_system WHERE id = 1`).Scan(&legacyName); err != nil {
		t.Fatalf("backup does not contain legacy schema/data: %v", err)
	}
	if legacyName != "A-System" {
		t.Fatalf("backup system_name = %q, want A-System", legacyName)
	}

	systems, err := store.ListSystems(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(systems) != 1 || systems[0].Description != "existing note" {
		t.Fatalf("migrated systems = %+v", systems)
	}
}

func TestSQLiteSystemMigrationDoesNotOverwriteExistingBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-system.db")
	createLegacySystemDatabase(t, path, legacySystemSchema, `
		INSERT INTO sys_system (id, system_code, system_name, description, enabled, created_at, updated_at)
			VALUES (1, 'A', 'A-System', '', 1, 1, 1)`)
	existingBackup := path + ".pre-migration.bak"
	if err := os.WriteFile(existingBackup, []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := NewSQLite(SQLiteConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	data, err := os.ReadFile(existingBackup)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "keep-me" {
		t.Fatalf("existing backup overwritten: %q", string(data))
	}
	timestamped, err := filepath.Glob(path + ".pre-migration-*.bak")
	if err != nil {
		t.Fatal(err)
	}
	if len(timestamped) != 1 {
		t.Fatalf("timestamped backups = %v, want exactly one", timestamped)
	}
	backup, err := sql.Open("sqlite", timestamped[0])
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	var count int
	if err := backup.QueryRow(`SELECT COUNT(*) FROM sys_system`).Scan(&count); err != nil {
		t.Fatalf("timestamped backup unreadable: %v", err)
	}
	if count != 1 {
		t.Fatalf("timestamped backup rows = %d, want 1", count)
	}
}

func TestSQLiteSystemMigrationFailureRollsBackAndRefusesStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-system.db")
	// Legacy databases could carry NULL enabled values; copying them into the
	// migrated NOT NULL column fails mid-transaction.
	nullableSchema := `CREATE TABLE sys_system (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		system_code TEXT NOT NULL UNIQUE,
		system_name TEXT NOT NULL UNIQUE,
		description TEXT NOT NULL DEFAULT '',
		enabled INTEGER,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	)`
	createLegacySystemDatabase(t, path, nullableSchema, `
		INSERT INTO sys_system (id, system_code, system_name, description, enabled, created_at, updated_at)
			VALUES (1, 'A', 'A-System', 'note-a', 1, 1, 1),
			       (2, 'B', 'B-System', 'note-b', NULL, 1, 1)`)

	store, err := NewSQLite(SQLiteConfig{Path: path})
	if err == nil {
		store.Close()
		t.Fatal("migration failure must refuse startup")
	}
	if !strings.Contains(err.Error(), "migrate system config schema") {
		t.Fatalf("unexpected migration error: %v", err)
	}
	if _, statErr := os.Stat(path + ".pre-migration.bak"); statErr != nil {
		t.Fatalf("backup missing after failed migration: %v", statErr)
	}

	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var systemName string
	if err := raw.QueryRow(`SELECT system_name FROM sys_system WHERE id = 1`).Scan(&systemName); err != nil {
		t.Fatalf("rolled back sys_system lost legacy column: %v", err)
	}
	if systemName != "A-System" {
		t.Fatalf("legacy row changed after rollback: %q", systemName)
	}
	var count int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM sys_system`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("rows after rollback = %d, %v; want 2", count, err)
	}
	var migratedTables int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'sys_system_migrated'`).Scan(&migratedTables); err != nil {
		t.Fatal(err)
	}
	if migratedTables != 0 {
		t.Fatal("failed migration left sys_system_migrated behind")
	}
}
