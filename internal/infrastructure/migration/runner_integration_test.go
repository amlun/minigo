package migration

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun/driver/pgdriver"
)

// migrationIntegrationDB creates and drops only a uniquely named schema. The
// runner connection pins search_path to it, so tests never touch application
// tables in public or any pre-existing schema.
func migrationIntegrationDB(t *testing.T) *sql.DB {
	t.Helper()
	if os.Getenv("MINIGO_INTEGRATION") != "1" {
		t.Skip("set MINIGO_INTEGRATION=1 and MINIGO_TEST_DB_DSN to run PostgreSQL integration tests")
	}
	dsn := os.Getenv("MINIGO_TEST_DB_DSN")
	if dsn == "" {
		t.Fatal("MINIGO_INTEGRATION=1 requires explicit MINIGO_TEST_DB_DSN")
	}

	admin := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn), pgdriver.WithTimeout(5*time.Second)))
	admin.SetMaxOpenConns(2)
	t.Cleanup(func() {
		if err := admin.Close(); err != nil {
			t.Errorf("close migration integration admin connection: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := admin.PingContext(ctx); err != nil {
		t.Fatalf("connect to migration integration PostgreSQL: %v", err)
	}

	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	schema := "minigo_migration_test_" + hex.EncodeToString(random[:])
	quotedSchema := `"` + strings.ReplaceAll(schema, `"`, `""`) + `"`
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+quotedSchema); err != nil {
		t.Fatalf("create isolated migration schema: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		if _, err := admin.ExecContext(cleanupCtx, "DROP SCHEMA "+quotedSchema+" CASCADE"); err != nil {
			t.Errorf("drop isolated migration schema %s: %v", schema, err)
		}
	})

	db := sql.OpenDB(pgdriver.NewConnector(
		pgdriver.WithDSN(dsn),
		pgdriver.WithTimeout(5*time.Second),
		pgdriver.WithConnParams(map[string]interface{}{"search_path": schema}),
	))
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close isolated migration database: %v", err)
		}
	})
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("connect through isolated search_path: %v", err)
	}
	var currentSchema string
	if err := db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&currentSchema); err != nil || currentSchema != schema {
		t.Fatalf("migration schema isolation failed: schema=%q want=%q err=%v", currentSchema, schema, err)
	}
	return db
}

func writeMigration(t *testing.T, dir, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
		t.Fatalf("write migration %s: %v", name, err)
	}
}

func runIntegrationMigration(t *testing.T, db *sql.DB, dir, command string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return (Runner{DB: db, Dir: dir, Output: &bytes.Buffer{}}).Run(ctx, command)
}

func migrationHistory(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query("SELECT version FROM schema_migrations ORDER BY version")
	if err != nil {
		t.Fatalf("read migration history: %v", err)
	}
	defer rows.Close()
	var versions []string
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			t.Fatalf("scan migration history: %v", err)
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate migration history: %v", err)
	}
	return versions
}

func requireMigrationHistory(t *testing.T, db *sql.DB, want ...string) {
	t.Helper()
	got := migrationHistory(t, db)
	if len(got) != len(want) {
		t.Fatalf("migration history = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("migration history = %v, want %v", got, want)
		}
	}
}

func waitForActiveMigrationQuery(t *testing.T, db *sql.DB, marker string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		var active bool
		err := db.QueryRowContext(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_stat_activity
				WHERE pid <> pg_backend_pid()
				  AND datname = current_database()
				  AND state = 'active'
				  AND query LIKE $1
			)`, "%"+marker+"%").Scan(&active)
		if err != nil {
			t.Fatalf("wait for migration query %q: %v", marker, err)
		}
		if active {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("migration query %q did not become active before timeout", marker)
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func TestRunnerIntegrationOrderedIdempotentAndExecutesDollarQuotedSQL(t *testing.T) {
	db := migrationIntegrationDB(t)
	dir := t.TempDir()
	writeMigration(t, dir, "20250102_second.sql", `-- +migrate Up
SELECT migration_add_value('second', 2);
-- +migrate Down
DELETE FROM migration_values WHERE value = 'second';
`)
	writeMigration(t, dir, "20250101_first.sql", `-- +migrate Up
CREATE TABLE migration_values (value TEXT NOT NULL, ordinal INTEGER NOT NULL);
CREATE FUNCTION migration_add_value(v TEXT, n INTEGER) RETURNS VOID LANGUAGE plpgsql AS $migration$
BEGIN
  -- +migrate Down is part of the function body comment, not a section marker.
  INSERT INTO migration_values(value, ordinal) VALUES (v, n);
END;
$migration$;
SELECT migration_add_value('first; value', 1);
-- +migrate Down
DROP FUNCTION migration_add_value(TEXT, INTEGER);
DROP TABLE migration_values;
`)

	var output bytes.Buffer
	runner := Runner{DB: db, Dir: dir, Output: &output}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := runner.Run(ctx, "up"); err != nil {
		t.Fatalf("apply ordered multi-statement migrations: %v", err)
	}
	if !strings.Contains(output.String(), "Applied 2 migration(s).") {
		t.Fatalf("up output does not report both migrations: %q", output.String())
	}
	requireMigrationHistory(t, db, "20250101_first.sql", "20250102_second.sql")
	var values string
	if err := db.QueryRowContext(ctx, "SELECT string_agg(value || ':' || ordinal::text, ',' ORDER BY ordinal) FROM migration_values").Scan(&values); err != nil {
		t.Fatalf("query migrated rows: %v", err)
	}
	if values != "first; value:1,second:2" {
		t.Fatalf("migration order or dollar-quoted function execution failed: got %q", values)
	}

	output.Reset()
	if err := runner.Run(ctx, "up"); err != nil {
		t.Fatalf("repeat up: %v", err)
	}
	if !strings.Contains(output.String(), "No pending migrations.") {
		t.Fatalf("repeat up output should report no pending migrations: %q", output.String())
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM migration_values").Scan(&count); err != nil || count != 2 {
		t.Fatalf("repeat up duplicated data: count=%d err=%v", count, err)
	}

	output.Reset()
	if err := runner.Run(ctx, "status"); err != nil {
		t.Fatalf("status: %v", err)
	}
	for _, version := range []string{"20250101_first.sql", "20250102_second.sql"} {
		if !strings.Contains(output.String(), version) || !strings.Contains(output.String(), "applied") {
			t.Fatalf("status does not report %s as applied: %q", version, output.String())
		}
	}
}

func TestRunnerIntegrationEachMigrationStartsWithOriginalSearchPath(t *testing.T) {
	db := migrationIntegrationDB(t)
	dir := t.TempDir()
	writeMigration(t, dir, "001_session_path.sql", `CREATE TEMP TABLE migration_temp_values (id INTEGER);
SET search_path TO pg_temp;
INSERT INTO migration_temp_values VALUES (1);
`)
	writeMigration(t, dir, "002_persistent.sql", `CREATE TABLE migration_persistent_values (id INTEGER);
INSERT INTO migration_persistent_values VALUES (2);
`)
	if err := runIntegrationMigration(t, db, dir, "up"); err != nil {
		t.Fatalf("apply migrations after a session search_path change: %v", err)
	}
	requireMigrationHistory(t, db, "001_session_path.sql", "002_persistent.sql")
	var present bool
	if err := db.QueryRow("SELECT to_regclass('migration_persistent_values') IS NOT NULL").Scan(&present); err != nil || !present {
		t.Fatalf("later migration escaped the original schema: present=%v err=%v", present, err)
	}
	var value int
	if err := db.QueryRow("SELECT id FROM migration_persistent_values").Scan(&value); err != nil || value != 2 {
		t.Fatalf("later migration did not persist in the original schema: value=%d err=%v", value, err)
	}
}

func TestRunnerIntegrationFailedMigrationRollsBackOnlyCurrentFile(t *testing.T) {
	db := migrationIntegrationDB(t)
	dir := t.TempDir()
	writeMigration(t, dir, "001_initial.sql", `CREATE TABLE migration_values (value INTEGER PRIMARY KEY);
INSERT INTO migration_values VALUES (1);
`)
	failedFile := "002_failing.sql"
	writeMigration(t, dir, failedFile, `INSERT INTO migration_values VALUES (2);
INSERT INTO relation_that_does_not_exist VALUES (3);
`)

	if err := runIntegrationMigration(t, db, dir, "up"); err == nil {
		t.Fatal("up succeeded despite a failing statement")
	}
	requireMigrationHistory(t, db, "001_initial.sql")
	var values string
	if err := db.QueryRow("SELECT string_agg(value::text, ',' ORDER BY value) FROM migration_values").Scan(&values); err != nil || values != "1" {
		t.Fatalf("failed migration was not rolled back while prior file remained: values=%q err=%v", values, err)
	}

	writeMigration(t, dir, failedFile, "INSERT INTO migration_values VALUES (2);\n")
	if err := runIntegrationMigration(t, db, dir, "up"); err != nil {
		t.Fatalf("retry corrected migration: %v", err)
	}
	requireMigrationHistory(t, db, "001_initial.sql", failedFile)
	if err := db.QueryRow("SELECT string_agg(value::text, ',' ORDER BY value) FROM migration_values").Scan(&values); err != nil || values != "1,2" {
		t.Fatalf("corrected migration retry result: values=%q err=%v", values, err)
	}
}

func TestRunnerIntegrationFailedRollbackIsAtomic(t *testing.T) {
	db := migrationIntegrationDB(t)
	dir := t.TempDir()
	const version = "001_rollback.sql"
	writeMigration(t, dir, version, `-- +migrate Up
CREATE TABLE rollback_values (value INTEGER PRIMARY KEY);
INSERT INTO rollback_values VALUES (7);
-- +migrate Down
DELETE FROM rollback_values;
INSERT INTO relation_that_does_not_exist VALUES (8);
`)
	if err := runIntegrationMigration(t, db, dir, "up"); err != nil {
		t.Fatalf("apply rollback fixture: %v", err)
	}
	if err := runIntegrationMigration(t, db, dir, "rollback"); err == nil {
		t.Fatal("rollback succeeded despite a failing Down statement")
	}
	requireMigrationHistory(t, db, version)
	var count int
	if err := db.QueryRow("SELECT count(*) FROM rollback_values").Scan(&count); err != nil || count != 1 {
		t.Fatalf("failed rollback changed data: count=%d err=%v", count, err)
	}

	writeMigration(t, dir, version, `-- +migrate Up
CREATE TABLE rollback_values (value INTEGER PRIMARY KEY);
INSERT INTO rollback_values VALUES (7);
-- +migrate Down
DROP TABLE rollback_values;
`)
	if err := runIntegrationMigration(t, db, dir, "rollback"); err != nil {
		t.Fatalf("retry corrected rollback: %v", err)
	}
	requireMigrationHistory(t, db)
	var table sql.NullString
	if err := db.QueryRow("SELECT to_regclass('rollback_values')::text").Scan(&table); err != nil || table.Valid {
		t.Fatalf("corrected rollback did not drop its table: table=%q valid=%t err=%v", table.String, table.Valid, err)
	}
}

func TestRunnerIntegrationNoDownAndMissingAppliedFile(t *testing.T) {
	db := migrationIntegrationDB(t)
	dir := t.TempDir()
	const version = "001_no_down.sql"
	writeMigration(t, dir, version, "CREATE TABLE no_down_values (value INTEGER);\n")
	if err := runIntegrationMigration(t, db, dir, "up"); err != nil {
		t.Fatalf("apply migration without Down: %v", err)
	}
	if err := runIntegrationMigration(t, db, dir, "rollback"); err == nil || !strings.Contains(err.Error(), "no Down") {
		t.Fatalf("rollback without Down error = %v, want a no Down error", err)
	}
	requireMigrationHistory(t, db, version)

	if err := os.Remove(filepath.Join(dir, version)); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := (Runner{DB: db, Dir: dir, Output: &output}).Run(ctx, "status"); err != nil {
		t.Fatalf("status with a missing applied migration: %v", err)
	}
	if !strings.Contains(output.String(), version) || !strings.Contains(output.String(), "missing") {
		t.Fatalf("status did not report missing applied migration: %q", output.String())
	}
	for _, command := range []string{"up", "rollback"} {
		if err := runIntegrationMigration(t, db, dir, command); err == nil || !strings.Contains(err.Error(), "missing") {
			t.Fatalf("%s with a missing applied file error = %v, want a missing-file error", command, err)
		}
	}
	requireMigrationHistory(t, db, version)
}

func TestRunnerIntegrationConcurrentUpAppliesOnce(t *testing.T) {
	db := migrationIntegrationDB(t)
	dir := t.TempDir()
	writeMigration(t, dir, "001_concurrent.sql", `CREATE TABLE concurrent_values (value INTEGER PRIMARY KEY);
INSERT INTO concurrent_values VALUES (1);
SELECT pg_sleep(0.8); /* migration_integration_concurrent_holder */
`)

	firstDone := make(chan error, 1)
	go func() {
		firstDone <- runIntegrationMigration(t, db, dir, "up")
	}()
	waitForActiveMigrationQuery(t, db, "migration_integration_concurrent_holder")
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- runIntegrationMigration(t, db, dir, "up")
	}()
	if err := <-firstDone; err != nil {
		t.Fatalf("first concurrent up: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("second concurrent up: %v", err)
	}
	requireMigrationHistory(t, db, "001_concurrent.sql")
	var count int
	if err := db.QueryRow("SELECT count(*) FROM concurrent_values").Scan(&count); err != nil || count != 1 {
		t.Fatalf("concurrent up applied migration more than once: count=%d err=%v", count, err)
	}
}

func TestRunnerIntegrationCanceledLockWaitCanRunAgain(t *testing.T) {
	db := migrationIntegrationDB(t)
	dir := t.TempDir()
	writeMigration(t, dir, "001_lock_holder.sql", `SELECT pg_sleep(1.5); /* migration_integration_cancel_holder */
CREATE TABLE lock_holder_values (value INTEGER PRIMARY KEY);
INSERT INTO lock_holder_values VALUES (1);
`)

	firstDone := make(chan error, 1)
	go func() {
		firstDone <- runIntegrationMigration(t, db, dir, "up")
	}()
	waitForActiveMigrationQuery(t, db, "migration_integration_cancel_holder")

	waitCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	waitErr := (Runner{DB: db, Dir: dir, Output: &bytes.Buffer{}}).Run(waitCtx, "up")
	cancel()
	if waitErr == nil || (!errors.Is(waitErr, context.DeadlineExceeded) && !strings.Contains(strings.ToLower(waitErr.Error()), "deadline")) {
		t.Errorf("waiting migration error = %v, want context deadline", waitErr)
	}
	if err := <-firstDone; err != nil {
		t.Fatalf("lock holder up: %v", err)
	}

	if err := runIntegrationMigration(t, db, dir, "up"); err != nil {
		t.Fatalf("up after canceled lock wait: %v", err)
	}
	requireMigrationHistory(t, db, "001_lock_holder.sql")
	var count int
	if err := db.QueryRow("SELECT count(*) FROM lock_holder_values").Scan(&count); err != nil || count != 1 {
		t.Fatalf("migration after canceled lock wait changed data unexpectedly: count=%d err=%v", count, err)
	}
}
