// Package migration applies PostgreSQL SQL files with transactional version tracking.
package migration

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Runner uses one dedicated PostgreSQL connection for the entire command.
// Callers should supply a context with a deadline, including time spent waiting
// for another migration process. DB remains owned by the caller.
type Runner struct {
	DB     *sql.DB
	Dir    string
	Output io.Writer
}

// Run accepts up (also migrate or the empty string), status, and rollback.
// SQL files are ordered lexically; each Up/Down and its history change commit
// together. A session advisory lock serializes commands for the same schema.
func (r Runner) Run(ctx context.Context, command string) (result error) {
	defer func() {
		if result == nil {
			return
		}
		if err := ctx.Err(); err != nil {
			result = errors.Join(result, err)
			return
		}
		// The socket deadline may fire before the context timer goroutine gets
		// scheduled. Classify that deadline consistently, including under -race.
		var timeout net.Error
		if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) && errors.As(result, &timeout) && timeout.Timeout() {
			result = errors.Join(result, context.DeadlineExceeded)
		}
	}()
	if command == "" || command == "migrate" {
		command = "up"
	}
	if command != "up" && command != "status" && command != "rollback" {
		return fmt.Errorf("unknown migration command %q; use up, status or rollback", command)
	}
	if r.DB == nil {
		return errors.New("migration database is required")
	}
	if r.Dir == "" {
		r.Dir = "migrations"
	}
	if r.Output == nil {
		r.Output = io.Discard
	}
	files, err := migrationFiles(r.Dir)
	if err != nil {
		return err
	}
	conn, err := r.DB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	// A session lock must never go back into the pool, even after cancellation
	// or a broken connection. Discard this physical session on every exit;
	// PostgreSQL releases all of its advisory locks when it disconnects.
	defer func() {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
	}()
	// pgdriver honors deadlines but does not interrupt an in-flight socket
	// read on context cancellation. Close its socket for SIGINT/SIGTERM too.
	stopCancel := func() bool { return false }
	if err := conn.Raw(func(raw any) error {
		if wire, ok := raw.(interface{ Conn() net.Conn }); ok {
			socket := wire.Conn()
			stopCancel = context.AfterFunc(ctx, func() { _ = socket.Close() })
		}
		return nil
	}); err != nil {
		return fmt.Errorf("prepare migration connection: %w", err)
	}
	defer stopCancel()
	var schema sql.NullString
	var searchPath string
	if err := conn.QueryRowContext(ctx, "SELECT current_schema(), current_setting('search_path')").Scan(&schema, &searchPath); err != nil {
		return fmt.Errorf("resolve migration schema: %w", err)
	}
	if !schema.Valid || schema.String == "" {
		return errors.New("no writable schema in search_path; configure an existing schema")
	}
	key := fnv.New64a()
	_, _ = key.Write([]byte("minigo/schema_migrations:" + schema.String))
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", int64(key.Sum64())); err != nil {
		return fmt.Errorf("wait for migration lock: %w", err)
	}
	// Pin history to the original schema, even if a file changes search_path.
	table := `"` + strings.ReplaceAll(schema.String, `"`, `""`) + `".schema_migrations`
	if _, err := conn.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS "+table+` (
		version TEXT NOT NULL PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`); err != nil {
		return fmt.Errorf("initialize schema_migrations: %w", err)
	}
	applied, err := appliedVersions(ctx, conn, table)
	if err != nil {
		return err
	}
	if command == "status" {
		return r.status(files, applied)
	}
	present := make(map[string]bool, len(files))
	for _, file := range files {
		present[file] = true
	}
	for _, version := range sortedVersions(applied) {
		if !present[version] {
			return fmt.Errorf("applied migration %q is missing from %s; restore the original file before continuing", version, r.Dir)
		}
	}
	if command == "rollback" {
		return r.rollback(ctx, conn, table, searchPath, applied)
	}
	count := 0
	for _, file := range files {
		if _, ok := applied[file]; ok {
			continue
		}
		sections, err := readMigration(r.Dir, file)
		if err != nil {
			return err
		}
		if err := executeMigration(ctx, conn, table, searchPath, file, sections.up, false); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(r.Output, "  apply  %s\n", file); err != nil {
			return err
		}
		count++
	}
	if count == 0 {
		_, err = fmt.Fprintln(r.Output, "No pending migrations.")
	} else {
		_, err = fmt.Fprintf(r.Output, "Applied %d migration(s).\n", count)
	}
	return err
}

func migrationFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read migration directory %q (run from the project root or use --dir): %w", dir, err)
	}
	var files []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		if !entry.Type().IsRegular() {
			return nil, fmt.Errorf("migration %q must be a regular SQL file", entry.Name())
		}
		files = append(files, entry.Name())
	}
	sort.Strings(files)
	return files, nil
}

func appliedVersions(ctx context.Context, conn *sql.Conn, table string) (map[string]time.Time, error) {
	rows, err := conn.QueryContext(ctx, "SELECT version, applied_at FROM "+table)
	if err != nil {
		return nil, fmt.Errorf("read migration history: %w", err)
	}
	defer rows.Close()
	versions := make(map[string]time.Time)
	for rows.Next() {
		var version string
		var applied time.Time
		if err := rows.Scan(&version, &applied); err != nil {
			return nil, fmt.Errorf("read migration history row: %w", err)
		}
		versions[version] = applied
	}
	return versions, rows.Err()
}

func sortedVersions(versions map[string]time.Time) []string {
	names := make([]string, 0, len(versions))
	for name := range versions {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (r Runner) status(files []string, applied map[string]time.Time) error {
	if _, err := fmt.Fprintf(r.Output, "%-50s  %-8s  %s\n", "Migration", "Status", "Applied At"); err != nil {
		return err
	}
	present := make(map[string]bool, len(files))
	for _, file := range files {
		present[file] = true
		if at, ok := applied[file]; ok {
			if _, err := fmt.Fprintf(r.Output, "%-50s  %-8s  %s\n", file, "applied", at.Local().Format(time.RFC3339)); err != nil {
				return err
			}
		} else if _, err := fmt.Fprintf(r.Output, "%-50s  %-8s\n", file, "pending"); err != nil {
			return err
		}
	}
	for _, version := range sortedVersions(applied) {
		if !present[version] {
			if _, err := fmt.Fprintf(r.Output, "%-50s  %-8s  %s\n", version, "missing", applied[version].Local().Format(time.RFC3339)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r Runner) rollback(ctx context.Context, conn *sql.Conn, table, searchPath string, applied map[string]time.Time) error {
	last := ""
	for version, at := range applied {
		if last == "" || at.After(applied[last]) || (at.Equal(applied[last]) && version > last) {
			last = version
		}
	}
	if last == "" {
		_, err := fmt.Fprintln(r.Output, "Nothing to roll back.")
		return err
	}
	sections, err := readMigration(r.Dir, last)
	if err != nil {
		return err
	}
	if strings.TrimSpace(sections.down) == "" {
		return fmt.Errorf("no Down section found in %s; cannot roll back", last)
	}
	if err := executeMigration(ctx, conn, table, searchPath, last, sections.down, true); err != nil {
		return err
	}
	_, err = fmt.Fprintf(r.Output, "Rolled back %s\n", last)
	return err
}

func readMigration(dir, file string) (sections, error) {
	content, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return sections{}, fmt.Errorf("read migration %s: %w", file, err)
	}
	parsed, err := parseMigration(string(content))
	if err != nil {
		return sections{}, fmt.Errorf("parse migration %s: %w", file, err)
	}
	return parsed, nil
}

func executeMigration(ctx context.Context, conn *sql.Conn, table, searchPath, version, content string, down bool) error {
	direction := "apply"
	if down {
		direction = "roll back"
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction for %s: %w", version, err)
	}
	defer tx.Rollback()
	// A committed SET in an earlier file can outlive its transaction. Start
	// every section with the caller's original path so unqualified objects
	// cannot silently move to a different schema in later migrations.
	if _, err := tx.ExecContext(ctx, "SELECT set_config('search_path', $1, true)", searchPath); err != nil {
		return fmt.Errorf("restore search_path for %s: %w", version, err)
	}
	// Send the whole section to PostgreSQL. Splitting on semicolons would break
	// quoted strings, functions and DO blocks.
	if _, err := tx.ExecContext(ctx, content); err != nil {
		return fmt.Errorf("%s %s: %w", direction, version, err)
	}
	if down {
		_, err = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE version = $1", version)
	} else {
		_, err = tx.ExecContext(ctx, "INSERT INTO "+table+" (version) VALUES ($1)", version)
	}
	if err != nil {
		return fmt.Errorf("record migration %s: %w", version, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration %s: %w", version, err)
	}
	return nil
}
