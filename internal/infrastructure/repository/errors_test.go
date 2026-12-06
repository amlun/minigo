package repository

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	apperrors "minigo/internal/domain/errors"
)

type testPostgresError struct {
	state string
	text  string
}

func (e testPostgresError) Error() string { return e.text }
func (e testPostgresError) Field(k byte) string {
	if k == 'C' {
		return e.state
	}
	return ""
}

type failingRowsResult struct{ err error }

func (r failingRowsResult) LastInsertId() (int64, error) { return 0, r.err }
func (r failingRowsResult) RowsAffected() (int64, error) { return 0, r.err }

func TestConvertErrorPreservesSemanticsAndRedactsValues(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	dbErr := testPostgresError{state: "23502", text: "rejected row phone=13800000000 password=private-hash"}
	wrapped := fmt.Errorf("execute INSERT with private-password: %w", dbErr)
	converted := ConvertError(wrapped)
	appErr, ok := apperrors.AsAppError(converted)
	if !ok || appErr.Type != apperrors.SystemError || !errors.Is(converted, wrapped) {
		t.Fatalf("database failure did not preserve cause and system semantics: %v", converted)
	}
	if strings.Contains(converted.Error(), "private") || strings.Contains(logs.String(), "private") || strings.Contains(logs.String(), "13800000000") {
		t.Fatalf("database values leaked: error=%v logs=%s", converted, logs.String())
	}
	if !strings.Contains(logs.String(), "23502") {
		t.Fatalf("safe SQLSTATE was not retained: %s", logs.String())
	}

	if err := ConvertError(fmt.Errorf("query: %w", sql.ErrNoRows)); !errors.Is(err, apperrors.ErrResourceNotFound) {
		t.Fatalf("missing query row was not classified as not found: %v", err)
	}
	duplicate := testPostgresError{state: "23505", text: "phone=13800000000 already exists"}
	if err := ConvertExecError(fmt.Errorf("insert: %w", duplicate)); !errors.Is(err, apperrors.ErrDuplicateResource) {
		t.Fatalf("unique violation was not classified as duplicate: %v", err)
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		wrapped := fmt.Errorf("private SQL parameters: %w", cause)
		got := ConvertError(wrapped)
		if !errors.Is(got, cause) || strings.Contains(got.Error(), "private") {
			t.Fatalf("cancellation cause was lost or SQL parameters leaked: %v", got)
		}
	}
	wrappedAppError := fmt.Errorf("operation: %w", apperrors.ErrInvalidParams)
	if got := ConvertError(wrappedAppError); got != wrappedAppError {
		t.Fatalf("typed application error was changed: got %v want %v", got, wrappedAppError)
	}
	if ConvertError(nil) != nil {
		t.Fatal("nil error converted to a failure")
	}
}

func TestWriteResultErrors(t *testing.T) {
	cause := errors.New("rows affected failed")
	for _, check := range []struct {
		name string
		fn   func(sql.Result, error) error
	}{
		{name: "update", fn: CheckUpdateResult},
		{name: "delete", fn: CheckDeleteResult},
	} {
		t.Run(check.name, func(t *testing.T) {
			if err := check.fn(driver.RowsAffected(1), nil); err != nil {
				t.Fatalf("successful write failed: %v", err)
			}
			if err := check.fn(driver.RowsAffected(0), nil); !errors.Is(err, apperrors.ErrResourceNotFound) {
				t.Fatalf("missing write target not detected: %v", err)
			}
			if err := check.fn(nil, nil); err == nil {
				t.Fatal("nil result should be a system failure")
			}
			if err := check.fn(failingRowsResult{cause}, nil); !errors.Is(err, cause) {
				t.Fatalf("rows affected failure lost: %v", err)
			}
			if err := check.fn(nil, cause); !errors.Is(err, cause) {
				t.Fatalf("execution failure lost: %v", err)
			}
		})
	}
}
