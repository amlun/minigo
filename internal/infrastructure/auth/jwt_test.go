package auth

import (
	"testing"
	"time"

	"minigo/internal/domain/entity"

	"github.com/golang-jwt/jwt/v5"
	"github.com/spf13/viper"
)

func useJWTSecret(t *testing.T, secret string) {
	t.Helper()
	previous := viper.Get("JWT_SECRET")
	viper.Set("JWT_SECRET", secret)
	t.Cleanup(func() { viper.Set("JWT_SECRET", previous) })
}

func TestGenerateTokenRoundTrip(t *testing.T) {
	useJWTSecret(t, "test-only-signing-key-with-at-least-32-bytes")
	for _, role := range []string{entity.RoleUser, entity.RoleAdmin, "editor", "tenant:owner"} {
		t.Run(role, func(t *testing.T) {
			token, err := GenerateToken(123, role, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			claims, err := ParseToken(token)
			if err != nil {
				t.Fatal(err)
			}
			if claims.UserID != 123 || claims.UserRole != role || claims.IssuedAt == nil || claims.ExpiresAt == nil {
				t.Fatalf("unexpected claims: %#v", claims)
			}
		})
	}
}

func TestParseTokenRejectsInvalidAlgorithmsAndClaims(t *testing.T) {
	const secret = "test-only-signing-key-with-at-least-32-bytes"
	useJWTSecret(t, secret)
	now := time.Now()
	tests := []struct {
		name   string
		method jwt.SigningMethod
		key    interface{}
		edit   func(jwt.MapClaims)
	}{
		{name: "HS384", method: jwt.SigningMethodHS384},
		{name: "HS512", method: jwt.SigningMethodHS512},
		{name: "unsigned", method: jwt.SigningMethodNone, key: jwt.UnsafeAllowNoneSignatureType},
		{name: "wrong signature", key: []byte("another-signing-key-with-at-least-32-bytes")},
		{name: "missing expiration", edit: func(c jwt.MapClaims) { delete(c, "exp") }},
		{name: "missing issued at", edit: func(c jwt.MapClaims) { delete(c, "iat") }},
		{name: "expired", edit: func(c jwt.MapClaims) { c["exp"] = now.Add(-time.Hour).Unix() }},
		{name: "future issued at", edit: func(c jwt.MapClaims) { c["iat"] = now.Add(time.Minute).Unix() }},
		{name: "future not before", edit: func(c jwt.MapClaims) { c["nbf"] = now.Add(time.Minute).Unix() }},
		{name: "invalid lifetime", edit: func(c jwt.MapClaims) { c["iat"] = c["exp"] }},
		{name: "zero user", edit: func(c jwt.MapClaims) { c["userId"] = 0 }},
		{name: "negative user", edit: func(c jwt.MapClaims) { c["userId"] = -1 }},
		{name: "missing user", edit: func(c jwt.MapClaims) { delete(c, "userId") }},
		{name: "missing role", edit: func(c jwt.MapClaims) { delete(c, "userRole") }},
		{name: "empty role", edit: func(c jwt.MapClaims) { c["userRole"] = "" }},
		{name: "blank role", edit: func(c jwt.MapClaims) { c["userRole"] = " \t" }},
		{name: "wrong claim type", edit: func(c jwt.MapClaims) { c["userId"] = "123" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims := jwt.MapClaims{
				"userId":   int64(123),
				"userRole": entity.RoleUser,
				"iat":      now.Add(-time.Minute).Unix(),
				"exp":      now.Add(time.Hour).Unix(),
			}
			if tt.edit != nil {
				tt.edit(claims)
			}
			method := tt.method
			if method == nil {
				method = jwt.SigningMethodHS256
			}
			key := tt.key
			if key == nil {
				key = []byte(secret)
			}
			token, err := jwt.NewWithClaims(method, claims).SignedString(key)
			if err != nil {
				t.Fatal(err)
			}
			if claims, err := ParseToken(token); err == nil || claims != nil {
				t.Fatalf("invalid token accepted: claims=%#v err=%v", claims, err)
			}
		})
	}
	if claims, err := ParseToken("not-a-token"); err == nil || claims != nil {
		t.Fatalf("malformed token accepted: claims=%#v err=%v", claims, err)
	}
}

func TestGenerateTokenRejectsInvalidIdentityAndLifetime(t *testing.T) {
	useJWTSecret(t, "test-only-signing-key-with-at-least-32-bytes")
	for _, tt := range []struct {
		name string
		id   int64
		role string
		ttl  time.Duration
	}{
		{name: "zero user", id: 0, role: entity.RoleUser, ttl: time.Hour},
		{name: "negative user", id: -1, role: entity.RoleUser, ttl: time.Hour},
		{name: "empty role", id: 1, role: "", ttl: time.Hour},
		{name: "blank role", id: 1, role: " \t", ttl: time.Hour},
		{name: "subsecond lifetime", id: 1, role: entity.RoleUser, ttl: time.Millisecond},
		{name: "zero lifetime", id: 1, role: entity.RoleUser},
		{name: "negative lifetime", id: 1, role: entity.RoleUser, ttl: -time.Hour},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if token, err := GenerateToken(tt.id, tt.role, tt.ttl); err == nil || token != "" {
				t.Fatalf("invalid token request accepted: err=%v", err)
			}
		})
	}
}

func TestEmptyJWTSecretFailsClosed(t *testing.T) {
	useJWTSecret(t, "")
	if token, err := GenerateToken(1, entity.RoleUser, time.Hour); err == nil || token != "" {
		t.Fatal("token was signed without a secret")
	}
	claims := jwt.MapClaims{"userId": 1, "userRole": entity.RoleUser, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte{})
	if err != nil {
		t.Fatal(err)
	}
	if claims, err := ParseToken(token); err == nil || claims != nil {
		t.Fatal("token signed with empty secret was accepted")
	}
}

func TestSessionJWTAndStatelessJWTCompatibility(t *testing.T) {
	useJWTSecret(t, "test-only-signing-key-with-at-least-32-bytes")
	const sessionID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sessionToken, err := GenerateSessionToken(42, "editor", sessionID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := ParseToken(sessionToken)
	if err != nil || claims.UserID != 42 || claims.UserRole != "editor" || claims.SessionID != sessionID {
		t.Fatalf("session token did not retain its identity: %+v %v", claims, err)
	}
	legacyToken, err := GenerateToken(42, "editor", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	legacyClaims, err := ParseToken(legacyToken)
	if err != nil || legacyClaims.UserID != 42 || legacyClaims.UserRole != "editor" || legacyClaims.SessionID != "" {
		t.Fatalf("optional SID broke stateless JWT: %+v %v", legacyClaims, err)
	}
	for _, id := range []string{"", " \t", string(make([]byte, 129))} {
		if token, err := GenerateSessionToken(42, "editor", id, time.Minute); err == nil || token != "" {
			t.Fatalf("invalid session ID accepted: %q, %v", id, err)
		}
	}
}
