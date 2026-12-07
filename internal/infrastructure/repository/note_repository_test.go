package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"minigo/internal/domain/entity"
	apperrors "minigo/internal/domain/errors"
	domainrepo "minigo/internal/domain/repository"
	"minigo/internal/infrastructure/tx"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
)

// A scripted standard-library driver verifies the SQL Bun actually executes.
// It deliberately does not evaluate SQL: PostgreSQL semantics live in the
// separately gated integration test.
type noteSQLStep struct {
	query              bool
	contains, excludes []string
	columns            []string
	rows               [][]driver.Value
	affected           int64
	err                error
}
type noteSQLState struct {
	steps                      []noteSQLStep
	statements                 []string
	begins, commits, rollbacks int
}
type noteSQLConnector struct{ state *noteSQLState }
type noteSQLDriver struct{ state *noteSQLState }
type noteSQLConn struct{ state *noteSQLState }
type noteSQLTx struct{ state *noteSQLState }
type noteSQLRows struct {
	columns []string
	rows    [][]driver.Value
}

func (c noteSQLConnector) Connect(context.Context) (driver.Conn, error) {
	return &noteSQLConn{c.state}, nil
}
func (c noteSQLConnector) Driver() driver.Driver         { return noteSQLDriver{c.state} }
func (d noteSQLDriver) Open(string) (driver.Conn, error) { return &noteSQLConn{d.state}, nil }
func (*noteSQLConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected prepare")
}
func (*noteSQLConn) Close() error                { return nil }
func (c *noteSQLConn) Begin() (driver.Tx, error) { c.state.begins++; return &noteSQLTx{c.state}, nil }
func (t *noteSQLTx) Commit() error               { t.state.commits++; return nil }
func (t *noteSQLTx) Rollback() error             { t.state.rollbacks++; return nil }
func (s *noteSQLState) next(query bool, statement string) (noteSQLStep, error) {
	s.statements = append(s.statements, statement)
	if len(s.steps) == 0 {
		return noteSQLStep{}, fmt.Errorf("unexpected SQL: %s", statement)
	}
	step := s.steps[0]
	s.steps = s.steps[1:]
	if step.query != query {
		return step, fmt.Errorf("unexpected SQL operation (query=%v): %s", query, statement)
	}
	for _, fragment := range step.contains {
		if !strings.Contains(statement, fragment) {
			return step, fmt.Errorf("SQL missing %q: %s", fragment, statement)
		}
	}
	for _, fragment := range step.excludes {
		if strings.Contains(statement, fragment) {
			return step, fmt.Errorf("SQL unexpectedly contains %q: %s", fragment, statement)
		}
	}
	return step, step.err
}
func (c *noteSQLConn) ExecContext(_ context.Context, statement string, _ []driver.NamedValue) (driver.Result, error) {
	step, err := c.state.next(false, statement)
	if err != nil {
		return nil, err
	}
	return driver.RowsAffected(step.affected), nil
}
func (c *noteSQLConn) QueryContext(_ context.Context, statement string, _ []driver.NamedValue) (driver.Rows, error) {
	step, err := c.state.next(true, statement)
	if err != nil {
		return nil, err
	}
	return &noteSQLRows{step.columns, step.rows}, nil
}
func (r *noteSQLRows) Columns() []string { return r.columns }
func (*noteSQLRows) Close() error        { return nil }
func (r *noteSQLRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}
func newNoteSQLDB(t *testing.T, steps ...noteSQLStep) (*bun.DB, *noteSQLState) {
	t.Helper()
	state := &noteSQLState{steps: steps}
	db := bun.NewDB(sql.OpenDB(noteSQLConnector{state}), pgdialect.New())
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
		if len(state.steps) != 0 {
			t.Errorf("%d SQL expectations unconsumed", len(state.steps))
		}
	})
	return db, state
}
func noteSQLColumns() []string {
	return []string{"id", "owner_id", "title", "content", "completed", "created_at", "updated_at", "deleted_at"}
}
func noteSQLRow() []driver.Value {
	created := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	return []driver.Value{int64(12), int64(7), "original", "body", true, created, created, nil}
}
func noteScopedSQL() []string {
	return []string{`"n"."owner_id" = 7`, `"n"."id" = 12`, `"n"."deleted_at" IS NULL`}
}

func TestNoteSQLReadsScopeOwnerAndExcludeDeleted(t *testing.T) {
	for _, lock := range []bool{false, true} {
		t.Run(fmt.Sprintf("lock=%v", lock), func(t *testing.T) {
			step := noteSQLStep{query: true, contains: append([]string{`FROM "notes" AS "n"`}, noteScopedSQL()...), columns: noteSQLColumns(), rows: [][]driver.Value{noteSQLRow()}}
			if lock {
				step.contains = append(step.contains, "FOR UPDATE")
			} else {
				step.excludes = []string{"FOR UPDATE"}
			}
			db, _ := newNoteSQLDB(t, step)
			repo := NewBunNoteRepository(db)
			read := repo.GetByID
			if lock {
				read = repo.GetForUpdate
			}
			n, err := read(context.Background(), 7, 12)
			if err != nil || n == nil || n.ID != 12 || n.OwnerID != 7 || n.Title != "original" || !n.Completed || n.DeletedAt != nil {
				t.Fatalf("read/scan failed: %#v %v", n, err)
			}
		})
	}
}

func TestNoteSQLUpdatePersistsFalseAndEmptyWithoutWritingIdentity(t *testing.T) {
	db, state := newNoteSQLDB(t, noteSQLStep{
		contains: append([]string{`UPDATE "notes" AS "n" SET`, `"title" = 'updated'`, `"content" = ''`, `"completed" = FALSE`, `"updated_at" =`}, noteScopedSQL()...),
		excludes: []string{`SET "id"`, `"owner_id" = 9`, `"created_at" =`, `"deleted_at" =`}, affected: 1,
	})
	n := &entity.Note{ID: 12, OwnerID: 7, Title: "updated", Completed: false}
	if err := NewBunNoteRepository(db).Update(context.Background(), 7, n); err != nil {
		t.Fatal(err)
	}
	set, _, ok := strings.Cut(state.statements[0], " WHERE ")
	if !ok || strings.Contains(set, `"owner_id"`) || strings.Contains(set, `"id" =`) || n.UpdatedAt.IsZero() {
		t.Fatalf("immutable columns written or timestamp missing: %s", state.statements[0])
	}
}

func TestNoteSQLDeleteIsOwnerScopedSoftDelete(t *testing.T) {
	for _, affected := range []int64{1, 0} {
		db, _ := newNoteSQLDB(t, noteSQLStep{contains: append([]string{`UPDATE "notes" AS "n" SET "deleted_at" =`}, noteScopedSQL()...), excludes: []string{"DELETE FROM"}, affected: affected})
		err := NewBunNoteRepository(db).Delete(context.Background(), 7, 12)
		if affected == 0 && !errors.Is(err, apperrors.ErrResourceNotFound) || affected == 1 && err != nil {
			t.Fatalf("soft delete result lost: %v", err)
		}
	}
}

func TestNoteSQLListSharesFiltersBetweenCountAndPage(t *testing.T) {
	completed := false
	filters := []string{`"n"."owner_id" = 7`, `"n"."completed" = FALSE`, `"n"."deleted_at" IS NULL`, `"n"."title" ILIKE '%50\%\_\\%'`, `OR ("n"."content" ILIKE '%50\%\_\\%')`}
	db, state := newNoteSQLDB(t,
		noteSQLStep{query: true, contains: append([]string{"SELECT count(*)"}, filters...), excludes: []string{"ORDER BY", "LIMIT", "OFFSET"}, columns: []string{"count"}, rows: [][]driver.Value{{int64(3)}}},
		noteSQLStep{query: true, contains: append([]string{`ORDER BY "n"."title" ASC, "n"."id" ASC LIMIT 2 OFFSET 2`}, filters...), columns: noteSQLColumns(), rows: [][]driver.Value{noteSQLRow()}},
	)
	notes, total, err := NewBunNoteRepository(db).List(context.Background(), 7, domainrepo.NoteListParams{Keyword: `50%_\`, Completed: &completed, Page: 2, PageSize: 2, SortBy: "title", SortOrder: "ASC"})
	if err != nil || total != 3 || len(notes) != 1 || notes[0].ID != 12 {
		t.Fatalf("filter/count/page failed: %#v total=%d err=%v SQL=%v", notes, total, err, state.statements)
	}
	// OR must be grouped inside owner AND conditions, never at the top level.
	for _, statement := range state.statements {
		if !strings.Contains(statement, `AND (("n"."title" ILIKE`) {
			t.Fatalf("keyword OR can bypass owner filter: %s", statement)
		}
	}
}

func TestNoteSQLListDefaultsAndHugePageRemainBounded(t *testing.T) {
	for _, tt := range []struct {
		name   string
		params domainrepo.NoteListParams
		order  string
	}{
		{name: "default", order: `ORDER BY "n"."created_at" DESC, "n"."id" DESC LIMIT 10`},
		{name: "id only and huge page", params: domainrepo.NoteListParams{SortBy: "id", Page: int(^uint(0) >> 1), PageSize: 1000}, order: `ORDER BY "n"."id" DESC LIMIT 100 OFFSET 2147483647`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, _ := newNoteSQLDB(t,
				noteSQLStep{query: true, contains: []string{`"n"."owner_id" = 7`, `"n"."deleted_at" IS NULL`}, columns: []string{"count"}, rows: [][]driver.Value{{int64(0)}}},
				noteSQLStep{query: true, contains: []string{tt.order}, columns: noteSQLColumns()},
			)
			notes, total, err := NewBunNoteRepository(db).List(context.Background(), 7, tt.params)
			if err != nil || notes == nil || len(notes) != 0 || total != 0 {
				t.Fatalf("empty page invalid: %#v %d %v", notes, total, err)
			}
		})
	}
}

type noteSQLPGError string

func (e noteSQLPGError) Error() string { return "PostgreSQL failure" }
func (e noteSQLPGError) Field(key byte) string {
	if key == 'C' {
		return string(e)
	}
	return ""
}

func TestNoteSQLConvertsMissingConflictsAndFailures(t *testing.T) {
	failure := errors.New("connection failure")
	for _, tt := range []struct {
		name string
		step noteSQLStep
		want error
		op   string
	}{
		{name: "missing read", op: "get", step: noteSQLStep{query: true, columns: noteSQLColumns()}, want: apperrors.ErrResourceNotFound},
		{name: "failed read", op: "get", step: noteSQLStep{query: true, err: failure}, want: failure},
		{name: "duplicate create", op: "create", step: noteSQLStep{query: true, err: noteSQLPGError("23505")}, want: apperrors.ErrDuplicateResource},
		{name: "duplicate update", op: "update", step: noteSQLStep{err: noteSQLPGError("23505")}, want: apperrors.ErrDuplicateResource},
		{name: "missing update", op: "update", step: noteSQLStep{}, want: apperrors.ErrResourceNotFound},
		{name: "failed delete", op: "delete", step: noteSQLStep{err: failure}, want: failure},
		{name: "failed count", op: "list", step: noteSQLStep{query: true, err: failure}, want: failure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, _ := newNoteSQLDB(t, tt.step)
			repo := NewBunNoteRepository(db)
			n := &entity.Note{ID: 12, OwnerID: 7, Title: "title", CreatedAt: time.Now(), UpdatedAt: time.Now()}
			var err error
			switch tt.op {
			case "get":
				var got *entity.Note
				got, err = repo.GetByID(context.Background(), 7, 12)
				if got != nil {
					t.Fatal("failed read returned note")
				}
			case "create":
				err = repo.Create(context.Background(), n)
			case "update":
				err = repo.Update(context.Background(), 7, n)
			case "delete":
				err = repo.Delete(context.Background(), 7, 12)
			case "list":
				var notes []entity.Note
				var total int
				notes, total, err = repo.List(context.Background(), 7, domainrepo.NoteListParams{})
				if notes != nil || total != 0 {
					t.Fatal("failed count returned data")
				}
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("error lost or misclassified: %v, want %v", err, tt.want)
			}
		})
	}
	db, _ := newNoteSQLDB(t,
		noteSQLStep{query: true, columns: []string{"count"}, rows: [][]driver.Value{{int64(2)}}},
		noteSQLStep{query: true, err: failure},
	)
	notes, total, err := NewBunNoteRepository(db).List(context.Background(), 7, domainrepo.NoteListParams{})
	if notes != nil || total != 0 || !errors.Is(err, failure) {
		t.Fatalf("failed scan exposed partial count: %#v %d %v", notes, total, err)
	}
}

func TestNoteSQLRejectsInvalidIdentityAndSortBeforeDatabase(t *testing.T) {
	db, state := newNoteSQLDB(t)
	repo := NewBunNoteRepository(db)
	for _, call := range []func() error{
		func() error { return repo.Create(context.Background(), nil) },
		func() error { return repo.Create(context.Background(), &entity.Note{}) },
		func() error { return repo.Create(context.Background(), &entity.Note{OwnerID: 7, Title: "missing id"}) },
		func() error {
			return repo.Create(context.Background(), &entity.Note{ID: -1, OwnerID: 7, Title: "negative id"})
		},
		func() error { _, err := repo.GetByID(context.Background(), 0, 12); return err },
		func() error { _, err := repo.GetForUpdate(context.Background(), 7, -1); return err },
		func() error { return repo.Update(context.Background(), 7, &entity.Note{ID: 12, OwnerID: 8}) },
		func() error { return repo.Delete(context.Background(), 0, 12) },
		func() error {
			_, _, err := repo.List(context.Background(), 7, domainrepo.NoteListParams{SortBy: `id; DELETE FROM notes`})
			return err
		},
		func() error {
			_, _, err := repo.List(context.Background(), 7, domainrepo.NoteListParams{SortOrder: "asc;--"})
			return err
		},
	} {
		if err := call(); err == nil {
			t.Fatal("invalid repository input accepted")
		}
	}
	if len(state.statements) != 0 {
		t.Fatalf("invalid input reached database: %v", state.statements)
	}
}

func TestNoteSQLUsesContextTransactionForEveryOperation(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		t.Run(fmt.Sprintf("rollback=%v", rollback), func(t *testing.T) {
			db, state := newNoteSQLDB(t,
				noteSQLStep{query: true, contains: []string{`INSERT INTO "notes"`}, columns: []string{"completed", "deleted_at"}, rows: [][]driver.Value{{false, nil}}},
				noteSQLStep{query: true, contains: []string{"FOR UPDATE"}, columns: noteSQLColumns(), rows: [][]driver.Value{noteSQLRow()}},
				noteSQLStep{contains: []string{`"completed" = FALSE`}, affected: 1},
				noteSQLStep{query: true, columns: noteSQLColumns(), rows: [][]driver.Value{noteSQLRow()}},
				noteSQLStep{query: true, columns: []string{"count"}, rows: [][]driver.Value{{int64(1)}}},
				noteSQLStep{query: true, columns: noteSQLColumns(), rows: [][]driver.Value{noteSQLRow()}},
				noteSQLStep{contains: []string{`SET "deleted_at" =`}, affected: 1},
			)
			// A nil fallback DB makes failure to propagate the transaction observable.
			repo := NewBunNoteRepository(nil)
			failure := errors.New("rollback requested")
			err := tx.NewManager(db).InTx(context.Background(), func(ctx context.Context) error {
				n := &entity.Note{ID: 12, OwnerID: 7, Title: "title", CreatedAt: time.Now(), UpdatedAt: time.Now()}
				if err := repo.Create(ctx, n); err != nil {
					return err
				}
				if _, err := repo.GetForUpdate(ctx, 7, 12); err != nil {
					return err
				}
				if err := repo.Update(ctx, 7, n); err != nil {
					return err
				}
				if _, err := repo.GetByID(ctx, 7, 12); err != nil {
					return err
				}
				if _, _, err := repo.List(ctx, 7, domainrepo.NoteListParams{}); err != nil {
					return err
				}
				if err := repo.Delete(ctx, 7, 12); err != nil {
					return err
				}
				if rollback {
					return failure
				}
				return nil
			})
			if rollback {
				if !errors.Is(err, failure) || state.rollbacks != 1 || state.commits != 0 {
					t.Fatalf("transaction not rolled back: %v %#v", err, state)
				}
			} else if err != nil || state.commits != 1 || state.rollbacks != 0 {
				t.Fatalf("transaction not committed: %v %#v", err, state)
			}
			if state.begins != 1 {
				t.Fatalf("unexpected transaction count: %#v", state)
			}
		})
	}
}
