package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"minigo/internal/domain/entity"
	apperrors "minigo/internal/domain/errors"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
)

// This driver exercises Bun's real scan/write hooks without a running database.
type userDBState struct {
	row      []driver.Value
	queryErr error
	execErr  error
	affected int64
	queries  []string
	executed []string
}

type userConnector struct{ state *userDBState }
type userDriver struct{ state *userDBState }
type userConn struct{ state *userDBState }
type userRows struct{ values []driver.Value }

func (c userConnector) Connect(context.Context) (driver.Conn, error) { return &userConn{c.state}, nil }
func (c userConnector) Driver() driver.Driver                        { return userDriver{c.state} }
func (d userDriver) Open(string) (driver.Conn, error)                { return &userConn{d.state}, nil }
func (c *userConn) Prepare(string) (driver.Stmt, error)              { return nil, errors.New("unexpected prepare") }
func (c *userConn) Close() error                                     { return nil }
func (c *userConn) Begin() (driver.Tx, error)                        { return nil, errors.New("unexpected transaction") }
func (c *userConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.state.executed = append(c.state.executed, query)
	if c.state.execErr != nil {
		return nil, c.state.execErr
	}
	return driver.RowsAffected(c.state.affected), nil
}
func (c *userConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.state.queries = append(c.state.queries, query)
	if c.state.queryErr != nil {
		return nil, c.state.queryErr
	}
	return &userRows{values: c.state.row}, nil
}
func (*userRows) Columns() []string {
	return []string{"id", "name", "phone", "password", "status", "deleted_at", "created_at", "updated_at"}
}
func (*userRows) Close() error { return nil }
func (r *userRows) Next(dest []driver.Value) error {
	if r.values == nil {
		return io.EOF
	}
	copy(dest, r.values)
	r.values = nil
	return nil
}

func newUserTestDB(t *testing.T, state *userDBState) *bun.DB {
	t.Helper()
	db := bun.NewDB(sql.OpenDB(userConnector{state}), pgdialect.New())
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func storedUserRow(t *testing.T) ([]driver.Value, string) {
	t.Helper()
	user := &entity.User{}
	if err := user.SetPassword("original-password"); err != nil {
		t.Fatal(err)
	}
	created := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	return []driver.Value{int64(42), "alice", "13800000000", user.Password, int64(entity.StatusNormal), nil, created, created}, user.Password
}

func TestBunUserRepositoryProfileUpdatePreservesStoredPassword(t *testing.T) {
	row, storedHash := storedUserRow(t)
	state := &userDBState{row: row, affected: 1}
	repo := NewBunUserRepository(newUserTestDB(t, state))
	user, err := repo.GetByID(context.Background(), 42)
	if err != nil {
		t.Fatal(err)
	}
	createdAt := user.CreatedAt
	user.Name = "UPDATED"
	if err := repo.Update(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	if user.Password != storedHash || user.CheckPassword("original-password") != nil {
		t.Fatal("actual Bun scan/update hooks rehashed an unchanged password")
	}
	if user.Name != "updated" || !user.CreatedAt.Equal(createdAt) || !user.UpdatedAt.After(createdAt) {
		t.Fatal("profile update did not preserve creation time and advance update time")
	}
	if len(state.executed) != 1 {
		t.Fatalf("expected one update, got %d", len(state.executed))
	}
	query := state.executed[0]
	setClause, _, ok := strings.Cut(query, " WHERE ")
	if !ok || strings.Contains(setClause, `"created_at" =`) || strings.Contains(setClause, `"deleted_at" =`) {
		t.Fatalf("update writes immutable or soft-delete columns: %s", query)
	}
	if !strings.Contains(query, storedHash) || !strings.Contains(query, `"deleted_at" IS NULL`) {
		t.Fatalf("update did not preserve hash or exclude deleted users: %s", query)
	}

	if err := user.SetPassword("replacement-password"); err != nil {
		t.Fatal(err)
	}
	changedHash := user.Password
	if err := repo.Update(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	if user.Password != changedHash || user.CheckPassword("replacement-password") != nil || user.CheckPassword("original-password") == nil {
		t.Fatal("actual Bun update hooks damaged the changed password")
	}
}

func TestUserBunSparseUpdatesDoNotRequirePassword(t *testing.T) {
	for _, useSet := range []bool{false, true} {
		state := &userDBState{affected: 1}
		db := newUserTestDB(t, state)
		user := &entity.User{ID: 42, Name: "UPDATED"}
		query := db.NewUpdate().Model(user).WherePK()
		if useSet {
			query.Set("status = ?", entity.StatusDisabled)
		} else {
			query.Column("name")
		}
		if _, err := query.Exec(context.Background()); err != nil {
			t.Fatalf("sparse update (Set=%v) failed: %v", useSet, err)
		}
		if len(state.executed) != 1 || strings.Contains(state.executed[0], "password") || user.Password != "" {
			t.Fatalf("sparse update touched password: %v", state.executed)
		}
	}
}

func TestBunUserRepositoryRejectsEmptyPasswordWrites(t *testing.T) {
	state := &userDBState{affected: 1}
	repo := NewBunUserRepository(newUserTestDB(t, state))
	user := &entity.User{ID: 42, Name: "alice"}
	for _, write := range []func(context.Context, *entity.User) error{repo.Create, repo.Update} {
		err := write(context.Background(), user)
		appErr, ok := apperrors.AsAppError(err)
		if !ok || appErr.Type != apperrors.ValidationError {
			t.Fatalf("expected empty-password validation error, got %v", err)
		}
	}
	if len(state.executed) != 0 || len(state.queries) != 0 {
		t.Fatal("empty password reached the database")
	}
}

func TestBunUserRepositoryRejectsInvalidPasswordBeforeDatabase(t *testing.T) {
	state := &userDBState{affected: 1}
	repo := NewBunUserRepository(newUserTestDB(t, state))
	err := repo.Create(context.Background(), &entity.User{ID: 1, Name: "alice", Phone: "13800000000", Password: strings.Repeat("x", 73)})
	appErr, ok := apperrors.AsAppError(err)
	if !ok || appErr.Type != apperrors.ValidationError {
		t.Fatalf("expected password validation error, got %v", err)
	}
	if len(state.executed) != 0 || len(state.queries) != 0 {
		t.Fatal("invalid password reached the database")
	}
}

func TestUserBunBulkInsertHashesEveryPassword(t *testing.T) {
	state := &userDBState{affected: 2}
	db := newUserTestDB(t, state)
	users := []entity.User{
		{ID: 1, Name: "ALICE", Phone: "13800000000", Password: "alice-password"},
		{ID: 2, Name: "BOB", Phone: "13800000001", Password: "bob-password"},
	}
	if _, err := db.NewInsert().Model(&users).Returning("").Exec(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i, password := range []string{"alice-password", "bob-password"} {
		if users[i].Password == password || users[i].CheckPassword(password) != nil || users[i].Name != strings.ToLower(users[i].Name) {
			t.Fatalf("bulk insert did not prepare user %d", i)
		}
	}
	if len(state.executed) != 1 || strings.Contains(state.executed[0], "alice-password") || strings.Contains(state.executed[0], "bob-password") {
		t.Fatal("bulk insert exposed plaintext passwords to the database")
	}
}

func TestBunUserRepositoryMissingAndFailedQueries(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want error
	}{
		{name: "missing", want: apperrors.ErrResourceNotFound},
		{name: "database failure", err: errors.New("connection failed")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			state := &userDBState{queryErr: tt.err}
			repo := NewBunUserRepository(newUserTestDB(t, state))
			for _, get := range []func(context.Context) (*entity.User, error){
				func(ctx context.Context) (*entity.User, error) { return repo.GetByID(ctx, 1) },
				func(ctx context.Context) (*entity.User, error) { return repo.GetByPhone(ctx, "13800000000") },
				func(ctx context.Context) (*entity.User, error) { return repo.GetForUpdate(ctx, 1) },
			} {
				user, err := get(context.Background())
				if user != nil || err == nil {
					t.Fatalf("expected nil user and error, got user=%#v err=%v", user, err)
				}
				if tt.want != nil && !errors.Is(err, tt.want) {
					t.Fatalf("expected %v, got %v", tt.want, err)
				}
				if tt.err != nil && (!errors.Is(err, tt.err) || errors.Is(err, apperrors.ErrResourceNotFound)) {
					t.Fatalf("database failure was lost or misclassified: %v", err)
				}
			}
		})
	}
}
