// Package session stores revocable login sessions. Refresh token plaintext never
// belongs in a Store; callers supply only SHA-256 hashes.
package session

import (
	"context"
	"errors"
	"time"
)

var (
	ErrNotFound = errors.New("session not found or expired")
	ErrInvalid  = errors.New("invalid refresh token")
	ErrReplay   = errors.New("refresh token replay; session revoked")
	ErrCapacity = errors.New("session store capacity reached")
	ErrExists   = errors.New("session already exists")
)

// Session expires at a fixed instant. Rotation must never extend ExpiresAt.
// PasswordVersion is a digest of the stored password hash, not the password.
type Session struct {
	ID              string    `json:"id"`
	UserID          int64     `json:"userId,string"`
	Role            string    `json:"role"`
	PasswordVersion string    `json:"passwordVersion"`
	FamilyHash      string    `json:"familyHash"`
	RefreshHash     string    `json:"refreshHash"`
	ExpiresAt       time.Time `json:"expiresAt"`
}

// Store implementations must atomically verify and replace the current hash.
// A matching family with a stale refresh hash revokes the whole session. An
// incorrect family must not revoke it (knowing an access-token SID is not proof).
type Store interface {
	Create(context.Context, Session) error
	Get(context.Context, string) (Session, error)
	Rotate(ctx context.Context, id, familyHash, currentHash, nextHash string, now time.Time) (Session, error)
	Revoke(context.Context, string) error
}
