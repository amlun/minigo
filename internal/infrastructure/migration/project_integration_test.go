package migration

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRunnerIntegrationProjectSchemaAndComposeBaseline(t *testing.T) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate project SQL")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(source), "../../.."))
	initial, err := os.ReadFile(filepath.Join(root, "migrations/001_init.sql"))
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := os.ReadFile(filepath.Join(root, "docker/migrations.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for _, compose := range []bool{false, true} {
		name := "empty database"
		if compose {
			name = "Compose baseline"
		}
		t.Run(name, func(t *testing.T) {
			db := migrationIntegrationDB(t)
			dir := t.TempDir()
			writeMigration(t, dir, "001_init.sql", string(initial))
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if compose {
				if _, err := db.ExecContext(ctx, string(initial)); err != nil {
					t.Fatalf("initialize users as Compose does: %v", err)
				}
				if _, err := db.ExecContext(ctx, string(baseline)); err != nil {
					t.Fatalf("register Compose baseline: %v", err)
				}
			}
			if err := runIntegrationMigration(t, db, dir, "up"); err != nil {
				t.Fatalf("apply project migrations: %v", err)
			}
			if err := runIntegrationMigration(t, db, dir, "up"); err != nil {
				t.Fatalf("repeat project migrations: %v", err)
			}
			requireMigrationHistory(t, db, "001_init.sql")
			if _, err := db.ExecContext(ctx, `INSERT INTO users (id, name, phone, password) VALUES (42, 'test', '13800138000', 'test-only-placeholder')`); err != nil {
				t.Fatalf("users table missing or changed by migration: %v", err)
			}
			if err := runIntegrationMigration(t, db, dir, "rollback"); err == nil || !strings.Contains(err.Error(), "no Down") {
				t.Fatalf("initial schema without Down must not be dropped: %v", err)
			}
			requireMigrationHistory(t, db, "001_init.sql")
		})
	}
}

func TestRunnerIntegrationCancellationInterruptsLockWait(t *testing.T) {
	db := migrationIntegrationDB(t)
	dir := t.TempDir()
	writeMigration(t, dir, "001_wait.sql", "SELECT pg_sleep(1); /* migration_explicit_cancel_holder */")
	holder := make(chan error, 1)
	go func() { holder <- runIntegrationMigration(t, db, dir, "up") }()
	waitForActiveMigrationQuery(t, db, "migration_explicit_cancel_holder")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiter := make(chan error, 1)
	go func() { waiter <- (Runner{DB: db, Dir: dir, Output: io.Discard}).Run(ctx, "up") }()
	waitForActiveMigrationQuery(t, db, "pg_advisory_lock")
	cancel()
	select {
	case err := <-waiter:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("canceled lock wait error=%v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Error("context cancellation did not interrupt PostgreSQL lock wait")
	}
	if err := <-holder; err != nil {
		t.Fatal(err)
	}
	if err := runIntegrationMigration(t, db, dir, "up"); err != nil {
		t.Fatalf("lock was not released after cancellation: %v", err)
	}
}

func TestRunnerIntegrationHistoryFailureRollsBackSQL(t *testing.T) {
	db := migrationIntegrationDB(t)
	dir := t.TempDir()
	writeMigration(t, dir, "001_initial.sql", "CREATE TABLE history_values (id int PRIMARY KEY); INSERT INTO history_values VALUES (1);")
	if err := runIntegrationMigration(t, db, dir, "up"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE schema_migrations ADD CONSTRAINT reject_second CHECK (version <> '002_rejected.sql')`); err != nil {
		t.Fatal(err)
	}
	writeMigration(t, dir, "002_rejected.sql", "CREATE TABLE unrecorded_table (id int); INSERT INTO history_values VALUES (2);")
	if err := runIntegrationMigration(t, db, dir, "up"); err == nil {
		t.Fatal("migration succeeded despite a rejected history write")
	}
	requireMigrationHistory(t, db, "001_initial.sql")
	var count int
	if err := db.QueryRow("SELECT count(*) FROM history_values").Scan(&count); err != nil || count != 1 {
		t.Fatalf("SQL survived failure to write history: count=%d err=%v", count, err)
	}
	var absent bool
	if err := db.QueryRow("SELECT to_regclass('unrecorded_table') IS NULL").Scan(&absent); err != nil || !absent {
		t.Fatalf("DDL survived failure to write history: absent=%v err=%v", absent, err)
	}
}
