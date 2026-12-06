package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"minigo/internal/domain/entity"
	apperrors "minigo/internal/domain/errors"
	"minigo/internal/domain/repository"
	"minigo/internal/infrastructure/auth"

	"github.com/spf13/viper"
)

type authUserRepoStub struct {
	repository.UserRepository
	getByPhone   func(context.Context, string) (*entity.User, error)
	getByID      func(context.Context, int64) (*entity.User, error)
	getForUpdate func(context.Context, int64) (*entity.User, error)
	create       func(context.Context, *entity.User) error
	update       func(context.Context, *entity.User) error
}

func (r authUserRepoStub) GetByPhone(ctx context.Context, phone string) (*entity.User, error) {
	return r.getByPhone(ctx, phone)
}
func (r authUserRepoStub) GetByID(ctx context.Context, id int64) (*entity.User, error) {
	return r.getByID(ctx, id)
}
func (r authUserRepoStub) GetForUpdate(ctx context.Context, id int64) (*entity.User, error) {
	return r.getForUpdate(ctx, id)
}
func (r authUserRepoStub) Create(ctx context.Context, user *entity.User) error {
	return r.create(ctx, user)
}
func (r authUserRepoStub) Update(ctx context.Context, user *entity.User) error {
	return r.update(ctx, user)
}

func TestLoginDoesNotEnumerateUsersOrHideRepositoryFailures(t *testing.T) {
	user := &entity.User{ID: 42}
	if err := user.SetPassword("correct-password"); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("database is unavailable")
	for _, tt := range []struct {
		name string
		user *entity.User
		err  error
		want error
	}{
		{name: "missing user", err: fmt.Errorf("find user: %w", apperrors.ErrResourceNotFound)},
		{name: "nil user"},
		{name: "wrong password", user: user},
		{name: "repository failure", err: failure, want: failure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewAuthService(authUserRepoStub{getByPhone: func(context.Context, string) (*entity.User, error) {
				return tt.user, tt.err
			}})
			token, err := svc.Login(context.Background(), "13800000000", "wrong-password")
			if token != "" || err == nil {
				t.Fatalf("login should fail without a token, got err=%v", err)
			}
			if tt.want != nil {
				if !errors.Is(err, tt.want) {
					t.Fatalf("repository failure was hidden: %v", err)
				}
				return
			}
			appErr, ok := apperrors.AsAppError(err)
			if !ok || appErr.Type != apperrors.AuthError || appErr.Code != ErrInvalidCredentials.Code || appErr.Message != ErrInvalidCredentials.Message {
				t.Fatalf("credential failures should be indistinguishable authentication errors: %v", err)
			}
		})
	}
}

func TestLoginRejectsDisabledAndDeletedUsers(t *testing.T) {
	deletedAt := time.Now()
	for _, tt := range []struct {
		name      string
		status    int16
		deletedAt *time.Time
	}{
		{name: "disabled", status: entity.StatusDisabled},
		{name: "unknown status", status: 2},
		{name: "deleted", deletedAt: &deletedAt},
	} {
		t.Run(tt.name, func(t *testing.T) {
			user := &entity.User{ID: 42, Status: tt.status, DeletedAt: tt.deletedAt}
			if err := user.SetPassword("correct-password"); err != nil {
				t.Fatal(err)
			}
			svc := NewAuthService(authUserRepoStub{getByPhone: func(context.Context, string) (*entity.User, error) { return user, nil }})
			if token, err := svc.Login(context.Background(), "13800000000", "correct-password"); token != "" || err == nil {
				t.Fatalf("inactive user received a token: err=%v", err)
			}
		})
	}
}

func TestLoginIssuesNormalUserToken(t *testing.T) {
	previousSecret, previousTTL := viper.Get("JWT_SECRET"), viper.Get("JWT_EXPIRE_DURATION")
	viper.Set("JWT_SECRET", "test-only-signing-key-with-at-least-32-bytes")
	viper.Set("JWT_EXPIRE_DURATION", "1h")
	t.Cleanup(func() {
		viper.Set("JWT_SECRET", previousSecret)
		viper.Set("JWT_EXPIRE_DURATION", previousTTL)
	})
	user := &entity.User{ID: 42, Status: entity.StatusNormal}
	if err := user.SetPassword("correct-password"); err != nil {
		t.Fatal(err)
	}
	svc := NewAuthService(authUserRepoStub{getByPhone: func(ctx context.Context, phone string) (*entity.User, error) {
		if phone != "13800000000" {
			t.Fatalf("phone was changed: %q", phone)
		}
		return user, nil
	}})
	token, err := svc.Login(context.Background(), "13800000000", "correct-password")
	if err != nil {
		t.Fatal(err)
	}
	claims, err := auth.ParseToken(token)
	if err != nil {
		t.Fatal(err)
	}
	if claims.UserID != 42 || claims.UserRole != entity.RoleUser {
		t.Fatalf("login issued an unexpected identity/role: %#v", claims)
	}
}
