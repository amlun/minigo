package entity

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	apperrors "minigo/internal/domain/errors"

	"github.com/uptrace/bun"
	"golang.org/x/crypto/bcrypt"
)

func TestUserPasswordSurvivesProfileUpdateAndChangesOnce(t *testing.T) {
	ctx := context.Background()
	user := &User{Name: "ALICE", Password: "original-password"}
	if err := user.BeforeAppendModel(ctx, bun.NewInsertQuery(nil)); err != nil {
		t.Fatal(err)
	}
	originalHash := user.Password
	if originalHash == "original-password" || user.CheckPassword("original-password") != nil {
		t.Fatal("insert did not hash the password")
	}
	if user.Name != "alice" {
		t.Fatalf("name not normalized: %q", user.Name)
	}

	// Simulate a newly scanned user, without carrying the in-memory hash marker.
	loaded := &User{ID: 1, Name: "BOB", Password: originalHash}
	if err := loaded.AfterScanRow(ctx); err != nil {
		t.Fatal(err)
	}
	if err := loaded.BeforeAppendModel(ctx, bun.NewUpdateQuery(nil)); err != nil {
		t.Fatal(err)
	}
	if loaded.Password != originalHash || loaded.CheckPassword("original-password") != nil {
		t.Fatal("profile update changed the stored password")
	}
	if err := loaded.SetPassword("new-password"); err != nil {
		t.Fatal(err)
	}
	newHash := loaded.Password
	for i := 0; i < 2; i++ {
		if err := loaded.BeforeAppendModel(ctx, bun.NewUpdateQuery(nil)); err != nil {
			t.Fatal(err)
		}
	}
	if loaded.Password != newHash || loaded.CheckPassword("new-password") != nil || loaded.CheckPassword("original-password") == nil {
		t.Fatal("password change or repeated update did not preserve the new password")
	}
}

func TestUserDoesNotTrustBcryptShapedPlaintext(t *testing.T) {
	input, err := bcrypt.GenerateFromPassword([]byte("another-users-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	user := &User{Password: string(input)}
	if err := user.BcryptPassword(); err != nil {
		t.Fatal(err)
	}
	if user.Password == string(input) || user.CheckPassword(string(input)) != nil || user.CheckPassword("another-users-password") == nil {
		t.Fatal("caller-supplied bcrypt string was trusted as a stored hash")
	}
}

func TestUserRejectsInvalidPasswordWithoutDestroyingHash(t *testing.T) {
	user := &User{}
	if err := user.SetPassword("valid-password"); err != nil {
		t.Fatal(err)
	}
	hash := user.Password
	for _, password := range []string{"", strings.Repeat("x", 73), strings.Repeat("界", 25)} {
		err := user.SetPassword(password)
		appErr, ok := apperrors.AsAppError(err)
		if !ok || appErr.Type != apperrors.ValidationError {
			t.Fatalf("expected password validation error, got %v", err)
		}
		if user.Password != hash || user.CheckPassword("valid-password") != nil {
			t.Fatal("rejected password destroyed existing hash")
		}
	}
	if err := user.SetPassword(strings.Repeat("x", 72)); err != nil {
		t.Fatalf("bcrypt maximum length should be accepted: %v", err)
	}
}

func TestUserJSONDoesNotExposePassword(t *testing.T) {
	user := &User{ID: 1, Name: "alice"}
	if err := user.SetPassword("private-password"); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(user)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "password") || strings.Contains(string(data), user.Password) || strings.Contains(string(data), "private-password") {
		t.Fatalf("user JSON exposed password material: %s", data)
	}
}
