package auth

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"minigo/internal/infrastructure/config"

	"github.com/golang-jwt/jwt/v5"
)

type Claims struct {
	UserID    int64  `json:"userId"`
	UserRole  string `json:"userRole"`
	SessionID string `json:"sid,omitempty"`
	jwt.RegisteredClaims
}

// Validate supplements JWT's signature and registered-claim validation.
func (c Claims) Validate() error {
	if c.UserID <= 0 {
		return fmt.Errorf("%w: invalid user ID", jwt.ErrTokenInvalidClaims)
	}
	// Roles belong to the application; the token layer only requires an identity.
	if strings.TrimSpace(c.UserRole) == "" {
		return fmt.Errorf("%w: invalid user role", jwt.ErrTokenInvalidClaims)
	}
	if c.IssuedAt == nil || c.ExpiresAt == nil || !c.ExpiresAt.After(c.IssuedAt.Time) {
		return fmt.Errorf("%w: invalid token lifetime", jwt.ErrTokenInvalidClaims)
	}
	return nil
}

func GenerateToken(userID int64, userRole string, ttl time.Duration) (string, error) {
	return generateToken(userID, userRole, "", ttl)
}

// GenerateSessionToken issues an access token tied to a revocable session.
// GenerateToken and ParseToken continue to support legacy tokens without a SID.
func GenerateSessionToken(userID int64, userRole, sessionID string, ttl time.Duration) (string, error) {
	if strings.TrimSpace(sessionID) == "" || len(sessionID) > 128 {
		return "", errors.New("JWT session ID must contain 1 to 128 bytes")
	}
	return generateToken(userID, userRole, sessionID, ttl)
}

func generateToken(userID int64, userRole, sessionID string, ttl time.Duration) (string, error) {
	secret := config.GetJWTSecret()
	if strings.TrimSpace(secret) == "" {
		return "", errors.New("JWT signing key is not configured")
	}
	if ttl < time.Second {
		return "", errors.New("JWT lifetime must be at least 1s")
	}
	now := time.Now()
	claims := Claims{
		UserID:    userID,
		UserRole:  userRole,
		SessionID: sessionID,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
			IssuedAt:  jwt.NewNumericDate(now),
		},
	}
	if err := claims.Validate(); err != nil {
		return "", err
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString([]byte(secret))
}

func ParseToken(tokenStr string) (*Claims, error) {
	secret := config.GetJWTSecret()
	if strings.TrimSpace(secret) == "" {
		return nil, errors.New("JWT signing key is not configured")
	}
	var claims Claims
	token, err := jwt.ParseWithClaims(tokenStr, &claims, func(token *jwt.Token) (interface{}, error) {
		if token.Method != jwt.SigningMethodHS256 {
			return nil, jwt.ErrSignatureInvalid
		}
		return []byte(secret), nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil {
		return nil, err
	}
	if token == nil || !token.Valid {
		return nil, jwt.ErrTokenInvalidClaims
	}
	return &claims, nil
}
