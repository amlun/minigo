package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
	"minigo/internal/domain/entity"
	"minigo/internal/infrastructure/auth"
	"minigo/internal/infrastructure/session"
)

func sessionTestService(t *testing.T) (*SessionService, *entity.User, *session.MemoryStore) {
	t.Helper()
	viper.Reset()
	viper.Set("JWT_SECRET", "session-test-only-32-byte-signing-secret")
	t.Cleanup(viper.Reset)
	u := &entity.User{ID: 42, Phone: "13800138000", Status: entity.StatusNormal}
	if err := u.SetPassword("password123"); err != nil {
		t.Fatal(err)
	}
	r := authUserRepoStub{getByPhone: func(context.Context, string) (*entity.User, error) { return u, nil }, getByID: func(context.Context, int64) (*entity.User, error) { return u, nil }}
	store := session.NewMemoryStore(16)
	svc, err := NewSessionService(r, store, SessionOptions{AccessTTL: time.Minute, RefreshTTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	return svc, u, store
}

func TestSessionLoginRefreshReplayAndLogout(t *testing.T) {
	svc, u, store := sessionTestService(t)
	ctx := context.Background()
	if tokens, err := svc.Login(ctx, u.Phone, "wrong"); err == nil || tokens.AccessToken != "" {
		t.Fatal("wrong password accepted")
	}
	tokens, err := svc.Login(ctx, u.Phone, "password123")
	if err != nil {
		t.Fatal(err)
	}
	claims, err := auth.ParseToken(tokens.AccessToken)
	if err != nil || claims.SessionID == "" {
		t.Fatalf("session token: %v", err)
	}
	stored, _ := store.Get(ctx, claims.SessionID)
	parts := strings.Split(tokens.RefreshToken, ".")
	if stored.FamilyHash == parts[1] || stored.RefreshHash == parts[2] || stored.PasswordVersion == u.Password {
		t.Fatal("store retained plaintext credential")
	}
	if err := svc.ValidateSession(ctx, claims.SessionID, u.ID); err != nil {
		t.Fatal(err)
	}
	rotated, err := svc.Refresh(ctx, tokens.RefreshToken)
	if err != nil || rotated.RefreshToken == tokens.RefreshToken {
		t.Fatalf("refresh: %v", err)
	}
	after, _ := store.Get(ctx, claims.SessionID)
	if !after.ExpiresAt.Equal(stored.ExpiresAt) {
		t.Fatal("refresh extended absolute lifetime")
	}
	if _, err := svc.Refresh(ctx, tokens.RefreshToken); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("replay: %v", err)
	}
	if err := svc.ValidateSession(ctx, claims.SessionID, u.ID); !errors.Is(err, ErrInvalidSession) {
		t.Fatal("old access survived replay")
	}
	tokens, err = svc.Login(ctx, u.Phone, "password123")
	if err != nil {
		t.Fatal(err)
	}
	claims, _ = auth.ParseToken(tokens.AccessToken)
	if err := svc.Logout(ctx, claims.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := svc.ValidateSession(ctx, claims.SessionID, u.ID); !errors.Is(err, ErrInvalidSession) {
		t.Fatal("access survived logout")
	}
	if _, err := svc.Refresh(ctx, tokens.RefreshToken); !errors.Is(err, ErrInvalidSession) {
		t.Fatal("refresh survived logout")
	}
}

func TestSessionStateChangesFailClosed(t *testing.T) {
	for _, kind := range []string{"password", "disabled", "deleted", "missing", "repository"} {
		for _, operation := range []string{"validate", "refresh"} {
			t.Run(kind+"/"+operation, func(t *testing.T) {
				svc, u, store := sessionTestService(t)
				ctx := context.Background()
				tokens, err := svc.Login(ctx, u.Phone, "password123")
				if err != nil {
					t.Fatal(err)
				}
				claims, err := auth.ParseToken(tokens.AccessToken)
				if err != nil {
					t.Fatal(err)
				}
				want := error(ErrInvalidSession)
				switch kind {
				case "password":
					if err := u.SetPassword("new-password"); err != nil {
						t.Fatal(err)
					}
				case "disabled":
					u.Status = entity.StatusDisabled
				case "deleted":
					now := time.Now()
					u.DeletedAt = &now
				case "missing":
					svc.users = authUserRepoStub{getByID: func(context.Context, int64) (*entity.User, error) { return nil, nil }}
				case "repository":
					svc.users = authUserRepoStub{getByID: func(context.Context, int64) (*entity.User, error) { return nil, errors.New("db private credentials") }}
					want = ErrSessionUnavailable
				}
				if operation == "validate" {
					err = svc.ValidateSession(ctx, claims.SessionID, claims.UserID)
				} else {
					_, err = svc.Refresh(ctx, tokens.RefreshToken)
				}
				if !errors.Is(err, want) {
					t.Fatalf("%s: %v, want %v", operation, err, want)
				}
				_, storedErr := store.Get(ctx, claims.SessionID)
				if kind == "repository" {
					if storedErr != nil {
						t.Fatalf("temporary user lookup failure destroyed session: %v", storedErr)
					}
				} else if !errors.Is(storedErr, session.ErrNotFound) {
					t.Fatalf("invalid account left its session active: %v", storedErr)
				}
			})
		}
	}
}

type brokenSessionStore struct{ session.Store }

func (brokenSessionStore) Get(context.Context, string) (session.Session, error) {
	return session.Session{}, errors.New("private store address")
}

func TestSessionStoreOutageAndLifetimeValidation(t *testing.T) {
	svc, u, _ := sessionTestService(t)
	svc.store = brokenSessionStore{}
	err := svc.ValidateSession(context.Background(), strings.Repeat("a", 64), u.ID)
	if !errors.Is(err, ErrSessionUnavailable) || strings.Contains(err.Error(), "private") {
		t.Fatalf("outage: %v", err)
	}
	for _, opts := range []SessionOptions{{AccessTTL: time.Millisecond, RefreshTTL: time.Hour}, {AccessTTL: time.Second, RefreshTTL: time.Second}} {
		if _, err := NewSessionService(svc.users, session.NewMemoryStore(1), opts); err == nil {
			t.Fatal("invalid lifetime accepted")
		}
	}
}

func TestSessionStoreFailuresReturnUnavailable(t *testing.T) {
	for _, operation := range []string{"create", "rotate", "revoke", "account-revoke"} {
		t.Run(operation, func(t *testing.T) {
			svc, user, store := sessionTestService(t)
			ctx := context.Background()
			var tokens SessionTokens
			var err error
			if operation != "create" {
				tokens, err = svc.Login(ctx, user.Phone, "password123")
				if err != nil {
					t.Fatal(err)
				}
			}
			privateErr := errors.New("private redis endpoint")
			svc.store = failingSessionOperationStore{Store: store, operation: operation, cause: privateErr}

			switch operation {
			case "create":
				_, err = svc.Login(ctx, user.Phone, "password123")
			case "rotate":
				_, err = svc.Refresh(ctx, tokens.RefreshToken)
			case "revoke":
				claims, parseErr := auth.ParseToken(tokens.AccessToken)
				if parseErr != nil {
					t.Fatal(parseErr)
				}
				err = svc.Logout(ctx, claims.SessionID)
			case "account-revoke":
				claims, parseErr := auth.ParseToken(tokens.AccessToken)
				if parseErr != nil {
					t.Fatal(parseErr)
				}
				if err := user.SetPassword("new-password"); err != nil {
					t.Fatal(err)
				}
				err = svc.ValidateSession(ctx, claims.SessionID, user.ID)
			}
			if !errors.Is(err, ErrSessionUnavailable) || strings.Contains(err.Error(), privateErr.Error()) {
				t.Fatalf("%s failure was not safely mapped to unavailable: %v", operation, err)
			}
		})
	}
}

type failingSessionOperationStore struct {
	session.Store
	operation string
	cause     error
}

func (s failingSessionOperationStore) Create(ctx context.Context, value session.Session) error {
	if s.operation == "create" {
		return s.cause
	}
	return s.Store.Create(ctx, value)
}
func (s failingSessionOperationStore) Rotate(ctx context.Context, id, familyHash, currentHash, nextHash string, now time.Time) (session.Session, error) {
	if s.operation == "rotate" {
		return session.Session{}, s.cause
	}
	return s.Store.Rotate(ctx, id, familyHash, currentHash, nextHash, now)
}
func (s failingSessionOperationStore) Revoke(ctx context.Context, id string) error {
	if s.operation == "revoke" || s.operation == "account-revoke" {
		return s.cause
	}
	return s.Store.Revoke(ctx, id)
}

func TestSessionRefreshRejectsWrongFamilyWithoutRevokingSession(t *testing.T) {
	svc, user, store := sessionTestService(t)
	ctx := context.Background()
	tokens, err := svc.Login(ctx, user.Phone, "password123")
	if err != nil {
		t.Fatal(err)
	}
	id, family, rotation, ok := parseSessionRefresh(tokens.RefreshToken)
	if !ok {
		t.Fatal("login returned an invalid refresh token")
	}
	wrongFamily := strings.Repeat("0", 64)
	if family == wrongFamily {
		wrongFamily = strings.Repeat("1", 64)
	}
	if _, err := svc.Refresh(ctx, id+"."+wrongFamily+"."+rotation); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("wrong family accepted: %v", err)
	}
	if _, err := store.Get(ctx, id); err != nil {
		t.Fatalf("wrong family revoked a session using its public SID: %v", err)
	}
	if _, err := svc.Refresh(ctx, tokens.RefreshToken); err != nil {
		t.Fatalf("wrong family consumed the legitimate refresh token: %v", err)
	}
}

func TestSessionRefreshSigningFailureDoesNotConsumeCurrentToken(t *testing.T) {
	svc, user, store := sessionTestService(t)
	ctx := context.Background()
	tokens, err := svc.Login(ctx, user.Phone, "password123")
	if err != nil {
		t.Fatal(err)
	}
	id, _, _, _ := parseSessionRefresh(tokens.RefreshToken)
	before, err := store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	secret := viper.Get("JWT_SECRET")
	viper.Set("JWT_SECRET", "")
	if failed, err := svc.Refresh(ctx, tokens.RefreshToken); !errors.Is(err, ErrSessionUnavailable) || failed.AccessToken != "" || failed.RefreshToken != "" {
		t.Fatalf("signing failure returned tokens: %+v %v", failed, err)
	}
	after, err := store.Get(ctx, id)
	if err != nil || after.RefreshHash != before.RefreshHash {
		t.Fatalf("signing failure consumed current refresh: %+v %v", after, err)
	}
	viper.Set("JWT_SECRET", secret)
	if _, err := svc.Refresh(ctx, tokens.RefreshToken); err != nil {
		t.Fatalf("refresh could not recover after signing key was restored: %v", err)
	}
}
