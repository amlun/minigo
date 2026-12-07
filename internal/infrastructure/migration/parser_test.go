package migration

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseMigrationSectionsAndSQLQuoting(t *testing.T) {
	for _, tc := range []struct {
		name, sql, up, down string
	}{
		{"plain SQL", "-- initial schema\nCREATE TABLE items (id int);\n", "CREATE TABLE items", ""},
		{"marked", "-- header\n-- +migrate Up\nCREATE TABLE items (id int);\n-- +migrate Down\nDROP TABLE items;", "CREATE TABLE items", "DROP TABLE items"},
		{"CRLF and BOM", "\ufeff-- +migrate Up\r\nSELECT 1;\r\n\t-- +migrate Down\r\nSELECT 2;", "SELECT 1;", "SELECT 2;"},
		{"long line", "SELECT '" + strings.Repeat("x", 100000) + "';", strings.Repeat("x", 100000), ""},
		{"dollar body", "-- +migrate Up\nDO $body$\nBEGIN\n-- +migrate Down\nRAISE NOTICE 'a; b';\nEND;\n$body$;\n-- +migrate Down\nSELECT 2;", "-- +migrate Down\nRAISE NOTICE", "SELECT 2;"},
		{"quoted text", "-- +migrate Up\nSELECT 'a'';\n-- +migrate Down\nb';\n-- +migrate Down\nSELECT 2;", "-- +migrate Down\nb'", "SELECT 2;"},
		{"nested comments", "/* outer /* nested */\n-- +migrate Down\n*/\nSELECT 1;", "SELECT 1;", ""},
		{"escaped literal", `SELECT E'a\';COMMIT;';`, "COMMIT", ""},
		{"quoted identifier", `CREATE TABLE "COMMIT;" ("id" int);`, `"COMMIT;"`, ""},
		{"prepare statement", "PREPARE lookup (int) AS SELECT $1;", "PREPARE lookup", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sections, err := parseMigration(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(sections.up, tc.up) || (tc.down != "" && !strings.Contains(sections.down, tc.down)) || (tc.down == "" && sections.down != "") {
				t.Fatalf("unexpected sections: up=%q down=%q", sections.up, sections.down)
			}
			if tc.down != "" && strings.Contains(sections.up, tc.down) {
				t.Fatalf("Down SQL leaked into Up: %q", sections.up)
			}
		})
	}
}

func TestParseMigrationRejectsInvalidSectionsAndTransactionControl(t *testing.T) {
	for _, content := range []string{
		"", "-- only a comment", "/* nested /* inner */ comment */; ;",
		"-- +migrate Down\nDROP TABLE items;",
		"-- +migrate Up\n-- +migrate Down\nSELECT 2;",
		"SELECT 1;\n-- +migrate Up\nSELECT 2;",
		"-- +migrate Up\nSELECT 1;\n-- +migrate Up\nSELECT 2;",
		"-- +migrate Up\nSELECT 1;\n-- +migrate Down\nSELECT 2;\n-- +migrate Down\nSELECT 3;",
		"-- +migrate Up\nSELECT 1;\n-- +migrate Down\n-- no SQL",
		"-- +migrate Ups\nSELECT 1;", "-- +migrate Up trailing\nSELECT 1;",
		"BEGIN; CREATE TABLE items (id int); COMMIT;", "SELECT 1;\n/* comment */ COMMIT;",
		"ROLLBACK;", "START TRANSACTION;", "END;", "ABORT;", "SAVEPOINT example;", "RELEASE SAVEPOINT example;",
		"PREPARE TRANSACTION 'detached';", "\\i another.sql",
		"-- +migrate Up\nSELECT 1;\n-- +migrate Down\nCOMMIT;",
		"SELECT 'unterminated;", `SELECT "unterminated;`, "DO $body$ BEGIN END;", "/* unterminated",
	} {
		t.Run(content, func(t *testing.T) {
			if _, err := parseMigration(content); err == nil {
				t.Fatalf("accepted invalid migration %q", content)
			}
		})
	}
}

func TestMigrationFilesOrderFilteringAndDirectoryErrors(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"010_later.sql", "002_first.sql", "notes.txt", "003_ignored.SQL"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("SELECT 1;"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "001_directory.sql"), 0700); err != nil {
		t.Fatal(err)
	}
	files, err := migrationFiles(dir)
	if err != nil || strings.Join(files, ",") != "002_first.sql,010_later.sql" {
		t.Fatalf("files=%v err=%v", files, err)
	}
	if _, err := migrationFiles(filepath.Join(dir, "missing")); err == nil || !strings.Contains(err.Error(), "--dir") {
		t.Fatalf("missing directory error=%v", err)
	}
	if err := os.Symlink(filepath.Join(dir, "002_first.sql"), filepath.Join(dir, "001_link.sql")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := migrationFiles(dir); err == nil {
		t.Fatal("SQL symlink accepted")
	}
}

func TestRunnerValidatesCommandBeforeDatabaseAccess(t *testing.T) {
	if err := (Runner{}).Run(context.Background(), "unexpected"); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("unknown command error=%v", err)
	}
	if err := (Runner{}).Run(context.Background(), "up"); err == nil || !strings.Contains(err.Error(), "database") {
		t.Fatalf("missing database error=%v", err)
	}
}
