package service

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"

	"minigo/internal/domain/entity"
	apperrors "minigo/internal/domain/errors"
	"minigo/internal/infrastructure/tx"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
)

type authTxState struct{ commits, rollbacks int }
type authTxConnector struct{ state *authTxState }
type authTxDriver struct{ state *authTxState }
type authTxConn struct{ state *authTxState }
type authTx struct{ state *authTxState }

func (c authTxConnector) Connect(context.Context) (driver.Conn, error) {
	return &authTxConn{c.state}, nil
}
func (c authTxConnector) Driver() driver.Driver         { return authTxDriver{c.state} }
func (d authTxDriver) Open(string) (driver.Conn, error) { return &authTxConn{d.state}, nil }
func (c *authTxConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected prepare")
}
func (c *authTxConn) Close() error              { return nil }
func (c *authTxConn) Begin() (driver.Tx, error) { return &authTx{c.state}, nil }
func (c *authTx) Commit() error                 { c.state.commits++; return nil }
func (c *authTx) Rollback() error               { c.state.rollbacks++; return nil }

func userServiceTxManager(t *testing.T) (*tx.Manager, *authTxState) {
	t.Helper()
	state := &authTxState{}
	db := bun.NewDB(sql.OpenDB(authTxConnector{state}), pgdialect.New())
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return tx.NewManager(db), state
}

func TestChangePasswordPreservesFailuresAndRejectsInvalidChanges(t *testing.T) {
	failure := errors.New("database is unavailable")
	for _, tt := range []struct {
		name    string
		missing bool
		repoErr error
		old     string
		new     string
		want    error
		typeOf  apperrors.ErrorType
	}{
		{name: "database failure", repoErr: failure, want: failure},
		{name: "missing row", repoErr: apperrors.ErrResourceNotFound, want: ErrUserNotFound},
		{name: "nil user", missing: true, want: ErrUserNotFound},
		{name: "incorrect old password", old: "incorrect-password", new: "new-password", typeOf: apperrors.AuthError},
		{name: "oversized new password", old: "old-password", new: strings.Repeat("x", 73), typeOf: apperrors.ValidationError},
		{name: "empty new password", old: "old-password", typeOf: apperrors.ValidationError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			manager, state := userServiceTxManager(t)
			user := &entity.User{ID: 1}
			if err := user.SetPassword("old-password"); err != nil {
				t.Fatal(err)
			}
			hash := user.Password
			updated := false
			svc := NewUserService(authUserRepoStub{
				getForUpdate: func(context.Context, int64) (*entity.User, error) {
					if tt.missing {
						return nil, nil
					}
					return user, tt.repoErr
				},
				update: func(context.Context, *entity.User) error { updated = true; return nil },
			}, manager)
			err := svc.ChangePassword(context.Background(), 1, tt.old, tt.new)
			if err == nil || updated || user.Password != hash {
				t.Fatalf("failed password change mutated or persisted user: err=%v updated=%v", err, updated)
			}
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Fatalf("error was hidden/misclassified: got %v want %v", err, tt.want)
			}
			if tt.typeOf != "" {
				appErr, ok := apperrors.AsAppError(err)
				if !ok || appErr.Type != tt.typeOf {
					t.Fatalf("unexpected error type: %v", err)
				}
			}
			if state.commits != 0 || state.rollbacks != 1 {
				t.Fatalf("failed operation did not roll back: %#v", state)
			}
		})
	}
}

func TestChangePasswordHashesBeforePersistence(t *testing.T) {
	manager, state := userServiceTxManager(t)
	user := &entity.User{ID: 1}
	if err := user.SetPassword("old-password"); err != nil {
		t.Fatal(err)
	}
	updated := false
	svc := NewUserService(authUserRepoStub{
		getForUpdate: func(context.Context, int64) (*entity.User, error) { return user, nil },
		update: func(ctx context.Context, updatedUser *entity.User) error {
			updated = true
			if updatedUser.Password == "new-password" || updatedUser.CheckPassword("new-password") != nil || updatedUser.CheckPassword("old-password") == nil {
				t.Fatal("repository received plaintext or incorrect replacement password")
			}
			return nil
		},
	}, manager)
	if err := svc.ChangePassword(context.Background(), 1, "old-password", "new-password"); err != nil {
		t.Fatal(err)
	}
	if !updated || state.commits != 1 || state.rollbacks != 0 {
		t.Fatalf("password change not committed: updated=%v tx=%#v", updated, state)
	}
}

func TestCreateUserHashesPasswordAndMapsDuplicate(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		name := "created"
		if duplicate {
			name = "duplicate"
		}
		t.Run(name, func(t *testing.T) {
			manager, state := userServiceTxManager(t)
			svc := NewUserService(authUserRepoStub{create: func(ctx context.Context, user *entity.User) error {
				if user.Password == "new-password" || user.CheckPassword("new-password") != nil {
					t.Fatal("create repository received plaintext password")
				}
				if duplicate {
					return apperrors.ErrDuplicateResource
				}
				return nil
			}}, manager)
			user, err := svc.CreateUser(context.Background(), CreateUserParams{Name: "alice", Phone: "13800000000", Password: "new-password"})
			if duplicate {
				if user != nil || !errors.Is(err, ErrUserExists) || state.rollbacks != 1 {
					t.Fatalf("duplicate user semantics lost: user=%#v err=%v tx=%#v", user, err, state)
				}
				return
			}
			if err != nil || user == nil || state.commits != 1 {
				t.Fatalf("user creation failed: user=%#v err=%v tx=%#v", user, err, state)
			}
		})
	}
}

func TestGetUserByIDHandlesNilAndPreservesDatabaseFailures(t *testing.T) {
	failure := errors.New("database is unavailable")
	for _, tt := range []struct {
		name string
		err  error
		want error
	}{
		{name: "nil user", want: ErrUserNotFound},
		{name: "missing user", err: apperrors.ErrResourceNotFound, want: ErrUserNotFound},
		{name: "database failure", err: failure, want: failure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewUserService(authUserRepoStub{getByID: func(context.Context, int64) (*entity.User, error) { return nil, tt.err }}, nil)
			if user, err := svc.GetUserByID(context.Background(), 1); user != nil || !errors.Is(err, tt.want) {
				t.Fatalf("unexpected user lookup: user=%#v err=%v want=%v", user, err, tt.want)
			}
		})
	}
}
