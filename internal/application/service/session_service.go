package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"minigo/internal/domain/entity"
	apperrors "minigo/internal/domain/errors"
	"minigo/internal/domain/repository"
	"minigo/internal/infrastructure/auth"
	"minigo/internal/infrastructure/session"
)

// SessionUnavailableError preserves an infrastructure cause without exposing it
// in its public message. Use errors.Is(err, ErrSessionUnavailable) for HTTP 503.
type SessionUnavailableError struct{ Cause error }

func (*SessionUnavailableError) Error() string   { return "session service is temporarily unavailable" }
func (e *SessionUnavailableError) Unwrap() error { return e.Cause }
func (*SessionUnavailableError) Is(target error) bool {
	_, ok := target.(*SessionUnavailableError)
	return ok
}

var (
	ErrSessionUnavailable = &SessionUnavailableError{}
	ErrInvalidSession     = apperrors.NewAuthError("SESSION_001", "会话无效或已过期")
)

// SessionOptions use absolute lifetimes; refreshing never extends RefreshTTL.
type SessionOptions struct {
	AccessTTL  time.Duration
	RefreshTTL time.Duration
}

type SessionTokens struct {
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	TokenType        string `json:"token_type"`
	ExpiresIn        int64  `json:"expires_in"`
	RefreshExpiresIn int64  `json:"refresh_expires_in"`
}

type SessionService struct {
	users repository.UserRepository
	store session.Store
	opts  SessionOptions
}

func NewSessionService(users repository.UserRepository, store session.Store, opts SessionOptions) (*SessionService, error) {
	if users == nil || store == nil {
		return nil, errors.New("session service requires a user repository and a store")
	}
	if opts.AccessTTL < time.Second || opts.RefreshTTL <= opts.AccessTTL {
		return nil, errors.New("session access lifetime must be at least 1s and refresh lifetime must exceed it")
	}
	return &SessionService{users: users, store: store, opts: opts}, nil
}

func (s *SessionService) Login(ctx context.Context, phone, password string) (SessionTokens, error) {
	user, err := s.users.GetByPhone(ctx, phone)
	if err != nil {
		if sessionUserMissing(err) {
			return SessionTokens{}, sessionCredentialsError()
		}
		return SessionTokens{}, sessionUnavailable(err)
	}
	if !sessionUserActive(user) || user.CheckPassword(password) != nil {
		return SessionTokens{}, sessionCredentialsError()
	}
	id, err := randomSessionSecret()
	if err != nil {
		return SessionTokens{}, sessionUnavailable(err)
	}
	family, err := randomSessionSecret()
	if err != nil {
		return SessionTokens{}, sessionUnavailable(err)
	}
	rotation, err := randomSessionSecret()
	if err != nil {
		return SessionTokens{}, sessionUnavailable(err)
	}
	value := session.Session{
		ID: id, UserID: user.ID, Role: entity.RoleUser,
		PasswordVersion: sessionDigest(user.Password),
		FamilyHash:      sessionDigest(family), RefreshHash: sessionDigest(rotation),
		ExpiresAt: time.Now().Add(s.opts.RefreshTTL),
	}
	tokens, err := s.tokens(value, id+"."+family+"."+rotation)
	if err != nil {
		return SessionTokens{}, err
	}
	if err := s.store.Create(ctx, value); err != nil {
		return SessionTokens{}, sessionUnavailable(err)
	}
	return tokens, nil
}

func (s *SessionService) Refresh(ctx context.Context, refreshToken string) (SessionTokens, error) {
	id, family, rotation, ok := parseSessionRefresh(refreshToken)
	if !ok {
		return SessionTokens{}, ErrInvalidSession
	}
	value, err := s.store.Get(ctx, id)
	if err != nil {
		return SessionTokens{}, sessionStoreError(err)
	}
	if !validSessionRecord(value, id, value.UserID) ||
		subtle.ConstantTimeCompare([]byte(value.FamilyHash), []byte(sessionDigest(family))) != 1 {
		return SessionTokens{}, ErrInvalidSession
	}
	if err := s.validateUser(ctx, value); err != nil {
		return SessionTokens{}, err
	}
	next, err := randomSessionSecret()
	if err != nil {
		return SessionTokens{}, sessionUnavailable(err)
	}
	// Prepare the access token before consuming the current refresh token, so a
	// missing signing key cannot strand a client after a successful rotation.
	tokens, err := s.tokens(value, id+"."+family+"."+next)
	if err != nil {
		return SessionTokens{}, err
	}
	_, err = s.store.Rotate(ctx, id, sessionDigest(family), sessionDigest(rotation), sessionDigest(next), time.Now())
	if err != nil {
		return SessionTokens{}, sessionStoreError(err)
	}
	return tokens, nil
}

// Logout is idempotent; the HTTP caller must obtain id from an authenticated SID.
func (s *SessionService) Logout(ctx context.Context, id string) error {
	if !validSessionSecret(id) {
		return ErrInvalidSession
	}
	if err := s.store.Revoke(ctx, id); err != nil {
		return sessionStoreError(err)
	}
	return nil
}

// ValidateSession checks revocation and the latest account state on every request.
func (s *SessionService) ValidateSession(ctx context.Context, id string, userID int64) error {
	if !validSessionSecret(id) || userID <= 0 {
		return ErrInvalidSession
	}
	value, err := s.store.Get(ctx, id)
	if err != nil {
		return sessionStoreError(err)
	}
	if !validSessionRecord(value, id, userID) {
		return ErrInvalidSession
	}
	return s.validateUser(ctx, value)
}

func (s *SessionService) validateUser(ctx context.Context, value session.Session) error {
	user, err := s.users.GetByID(ctx, value.UserID)
	if err != nil && !sessionUserMissing(err) {
		return sessionUnavailable(err)
	}
	if err != nil || !sessionUserActive(user) || user.ID != value.UserID ||
		subtle.ConstantTimeCompare([]byte(value.PasswordVersion), []byte(sessionDigest(user.Password))) != 1 {
		if err := s.store.Revoke(ctx, value.ID); err != nil {
			return sessionUnavailable(err)
		}
		return ErrInvalidSession
	}
	return nil
}

func (s *SessionService) tokens(value session.Session, refreshToken string) (SessionTokens, error) {
	now := time.Now()
	remaining := value.ExpiresAt.Sub(now)
	if remaining < time.Second {
		return SessionTokens{}, ErrInvalidSession
	}
	ttl := min(s.opts.AccessTTL, remaining)
	access, err := auth.GenerateSessionToken(value.UserID, value.Role, value.ID, ttl)
	if err != nil {
		return SessionTokens{}, sessionUnavailable(err)
	}
	return SessionTokens{
		AccessToken: access, RefreshToken: refreshToken, TokenType: "Bearer",
		ExpiresIn: int64(ttl / time.Second), RefreshExpiresIn: int64(remaining / time.Second),
	}, nil
}

func sessionUserActive(user *entity.User) bool {
	return user != nil && user.ID > 0 && user.DeletedAt == nil && user.Status == entity.StatusNormal && user.Password != ""
}

func validSessionRecord(value session.Session, id string, userID int64) bool {
	return value.ID == id && userID > 0 && value.UserID == userID && value.ExpiresAt.After(time.Now()) &&
		value.PasswordVersion != "" && strings.TrimSpace(value.Role) != ""
}

func sessionUserMissing(err error) bool {
	return errors.Is(err, apperrors.ErrResourceNotFound) || errors.Is(err, ErrUserNotFound) || errors.Is(err, sql.ErrNoRows)
}

func sessionCredentialsError() error {
	return apperrors.NewAuthError(ErrInvalidCredentials.Code, ErrInvalidCredentials.Message)
}

func sessionUnavailable(err error) error { return &SessionUnavailableError{Cause: err} }

func sessionStoreError(err error) error {
	if errors.Is(err, session.ErrNotFound) || errors.Is(err, session.ErrInvalid) || errors.Is(err, session.ErrReplay) {
		return ErrInvalidSession
	}
	return sessionUnavailable(err)
}

func randomSessionSecret() (string, error) {
	var value [32]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

func sessionDigest(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func validSessionSecret(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, ch := range value {
		if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f') {
			return false
		}
	}
	return true
}

func parseSessionRefresh(token string) (id, family, rotation string, ok bool) {
	if len(token) != 3*64+2 {
		return "", "", "", false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || !validSessionSecret(parts[0]) || !validSessionSecret(parts[1]) || !validSessionSecret(parts[2]) {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}
