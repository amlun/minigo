package repository

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	appsvc "minigo/internal/application/service"
	"minigo/internal/domain/entity"
	apperrors "minigo/internal/domain/errors"
	domainrepo "minigo/internal/domain/repository"
	"minigo/internal/infrastructure/tx"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"
)

// This test uses only a new randomly named schema. It never initializes,
// truncates, or drops pre-existing application tables.
func noteIntegrationDB(t *testing.T) *bun.DB {
	t.Helper()
	if os.Getenv("MINIGO_INTEGRATION") != "1" {
		t.Skip("set MINIGO_INTEGRATION=1 and MINIGO_TEST_DB_DSN to run PostgreSQL integration tests")
	}
	dsn := os.Getenv("MINIGO_TEST_DB_DSN")
	if dsn == "" {
		t.Fatal("MINIGO_INTEGRATION=1 requires explicit MINIGO_TEST_DB_DSN")
	}
	admin := bun.NewDB(sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn), pgdriver.WithTimeout(5*time.Second))), pgdialect.New())
	t.Cleanup(func() {
		if err := admin.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := admin.PingContext(ctx); err != nil {
		t.Fatalf("PostgreSQL connection failed: %v", err)
	}
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	schema := "minigo_notes_test_" + hex.EncodeToString(random[:])
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA ?", bun.Ident(schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		if _, err := admin.ExecContext(cleanupCtx, "DROP SCHEMA ? CASCADE", bun.Ident(schema)); err != nil {
			t.Errorf("cleanup isolated schema failed: %v", err)
		}
	})
	db := bun.NewDB(sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn), pgdriver.WithTimeout(5*time.Second), pgdriver.WithConnParams(map[string]interface{}{"search_path": schema}))), pgdialect.New())
	db.SetMaxOpenConns(4)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	var current string
	if err := db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&current); err != nil || current != schema {
		t.Fatalf("schema isolation failed: schema=%q err=%v", current, err)
	}
	// The notes example references users; only this schema's minimal owner table
	// is needed to exercise that foreign key.
	if _, err := db.ExecContext(ctx, "CREATE TABLE users (id BIGINT PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO users (id) VALUES (7), (8)"); err != nil {
		t.Fatal(err)
	}
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate notes schema")
	}
	schemaSQL, err := os.ReadFile(filepath.Join(filepath.Dir(source), "../../../examples/notes/schema.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range strings.Split(string(schemaSQL), ";") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("initialize isolated notes schema: %v", err)
		}
	}
	return db
}

func TestNoteIntegrationPostgresCRUDIsolationFilteringAndRollback(t *testing.T) {
	db := noteIntegrationDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	repo := NewBunNoteRepository(db)
	manager := tx.NewManager(db)
	svc := appsvc.NewNoteService(repo, manager)
	created := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	deleted := created.Add(time.Hour)
	fixtures := []entity.Note{
		{ID: 101, OwnerID: 7, Title: "Alpha", Content: `target 50%_\MiXeD`, CreatedAt: created, UpdatedAt: created},
		{ID: 102, OwnerID: 7, Title: "Beta", Content: "plain", Completed: true, CreatedAt: created, UpdatedAt: created},
		{ID: 103, OwnerID: 7, Title: "Gamma", Content: `50AAx\mixed`, CreatedAt: created, UpdatedAt: created},
		{ID: 104, OwnerID: 8, Title: "Alpha", Content: `target 50%_\MiXeD`, CreatedAt: created, UpdatedAt: created},
		{ID: 105, OwnerID: 7, Title: "Archived", Content: `target 50%_\MiXeD`, CreatedAt: created, UpdatedAt: created, DeletedAt: &deleted},
		{ID: 106, OwnerID: 7, Title: "Delta", Content: `target 50%_\MiXeD`, CreatedAt: created, UpdatedAt: created},
	}
	for i := range fixtures {
		if err := repo.Create(ctx, &fixtures[i]); err != nil {
			t.Fatal(err)
		}
	}
	f := false
	for _, tt := range []struct {
		page int
		id   int64
	}{{1, 101}, {2, 106}} {
		notes, total, err := svc.List(ctx, 7, domainrepo.NoteListParams{Keyword: `50%_\mixed`, Completed: &f, SortBy: "title", SortOrder: "asc", Page: tt.page, PageSize: 1})
		if err != nil || total != 2 || len(notes) != 1 || notes[0].ID != tt.id {
			t.Fatalf("literal keyword/filter/page/owner failed: notes=%#v total=%d err=%v", notes, total, err)
		}
	}
	notes, total, err := svc.List(ctx, 8, domainrepo.NoteListParams{Keyword: `50%_\mixed`, Completed: &f})
	if err != nil || total != 1 || len(notes) != 1 || notes[0].ID != 104 {
		t.Fatalf("owner isolation failed: %#v %d %v", notes, total, err)
	}
	notes, total, err = svc.List(ctx, 7, domainrepo.NoteListParams{PageSize: 2})
	if err != nil || total != 4 || len(notes) != 2 || notes[0].ID != 106 || notes[1].ID != 103 {
		t.Fatalf("equal timestamp pagination is unstable: %#v %d %v", notes, total, err)
	}
	notes, total, err = svc.List(ctx, 7, domainrepo.NoteListParams{Keyword: `' OR true --`})
	if err != nil || total != 0 || len(notes) != 0 {
		t.Fatalf("SQL-like keyword was interpreted as SQL: %#v %d %v", notes, total, err)
	}
	for _, id := range []int64{104, 105, 999} {
		if n, err := svc.Get(ctx, 7, id); n != nil || !errors.Is(err, appsvc.ErrNoteNotFound) {
			t.Fatalf("missing/foreign/deleted row disclosed: %#v %v", n, err)
		}
		if n, err := svc.Update(ctx, 7, id, appsvc.UpdateNoteParams{Completed: &f}); n != nil || !errors.Is(err, appsvc.ErrNoteNotFound) {
			t.Fatalf("foreign/deleted update accepted: %#v %v", n, err)
		}
		if err := svc.Delete(ctx, 7, id); !errors.Is(err, appsvc.ErrNoteNotFound) {
			t.Fatalf("foreign/deleted delete accepted: %v", err)
		}
	}
	if n, err := svc.Create(ctx, 7, appsvc.CreateNoteParams{Title: "  Alpha  "}); n != nil || !errors.Is(err, apperrors.ErrDuplicateResource) {
		t.Fatalf("owner/title uniqueness failed: %#v %v", n, err)
	}
	alpha := "Alpha"
	if n, err := svc.Update(ctx, 7, 102, appsvc.UpdateNoteParams{Title: &alpha}); n != nil || !errors.Is(err, apperrors.ErrDuplicateResource) {
		t.Fatalf("update conflict not returned: %#v %v", n, err)
	}
	beta, err := svc.Get(ctx, 7, 102)
	if err != nil || beta.Title != "Beta" || !beta.Completed {
		t.Fatalf("conflicting update did not roll back: %#v %v", beta, err)
	}
	empty := ""
	beta, err = svc.Update(ctx, 7, 102, appsvc.UpdateNoteParams{Content: &empty, Completed: &f})
	if err != nil || beta.Title != "Beta" || beta.Content != "" || beta.Completed || !beta.CreatedAt.Equal(created) || !beta.UpdatedAt.After(created) {
		t.Fatalf("PATCH false/empty/omitted failed: %#v %v", beta, err)
	}
	persisted, err := svc.Get(ctx, 7, 102)
	if err != nil || persisted.Content != "" || persisted.Completed || persisted.Title != "Beta" {
		t.Fatalf("PATCH was not persisted: %#v %v", persisted, err)
	}
	if err := svc.Delete(ctx, 7, 101); err != nil {
		t.Fatal(err)
	}
	var deletedAt sql.NullTime
	if err := db.QueryRowContext(ctx, "SELECT deleted_at FROM notes WHERE id = 101").Scan(&deletedAt); err != nil || !deletedAt.Valid {
		t.Fatalf("delete removed physical row: deleted_at=%v err=%v", deletedAt, err)
	}
	if _, err := svc.Get(ctx, 7, 101); !errors.Is(err, appsvc.ErrNoteNotFound) {
		t.Fatalf("deleted note remains readable: %v", err)
	}
	if err := svc.Delete(ctx, 7, 101); !errors.Is(err, appsvc.ErrNoteNotFound) {
		t.Fatalf("repeated delete should be not found: %v", err)
	}
	if n, err := svc.Create(ctx, 7, appsvc.CreateNoteParams{Title: "Alpha"}); err != nil || n == nil {
		t.Fatalf("soft deletion did not release title: %#v %v", n, err)
	}

	// Mutate and delete existing rows plus create a new one, then abort. Every
	// repository method must select the transaction handle from ctx.
	abort := errors.New("intentional rollback")
	err = manager.InTx(ctx, func(txCtx context.Context) error {
		n, err := repo.GetForUpdate(txCtx, 7, 102)
		if err != nil {
			return err
		}
		n.Title, n.Content, n.Completed = "rolled back", "uncommitted", true
		if err := repo.Update(txCtx, 7, n); err != nil {
			return err
		}
		if err := repo.Delete(txCtx, 7, 103); err != nil {
			return err
		}
		if err := repo.Create(txCtx, &entity.Note{ID: 9999, OwnerID: 7, Title: "uncommitted create", CreatedAt: created, UpdatedAt: created}); err != nil {
			return err
		}
		inside, err := repo.GetByID(txCtx, 7, 102)
		if err != nil || inside.Content != "uncommitted" {
			t.Fatalf("transaction cannot read own write: %#v %v", inside, err)
		}
		insideList, count, err := repo.List(txCtx, 7, domainrepo.NoteListParams{Keyword: "uncommitted"})
		if err != nil || count != 2 || len(insideList) != 2 {
			t.Fatalf("list bypassed transaction context: %#v %d %v", insideList, count, err)
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatalf("rollback cause lost: %v", err)
	}
	after, err := svc.Get(ctx, 7, 102)
	if err != nil || after.Title != persisted.Title || after.Content != persisted.Content || after.Completed != persisted.Completed || !after.UpdatedAt.Equal(persisted.UpdatedAt) {
		t.Fatalf("update survived rollback: %#v %v", after, err)
	}
	if _, err := svc.Get(ctx, 7, 103); err != nil {
		t.Fatalf("delete survived rollback: %v", err)
	}
	if _, err := svc.Get(ctx, 7, 9999); !errors.Is(err, appsvc.ErrNoteNotFound) {
		t.Fatalf("insert survived rollback: %v", err)
	}
}
