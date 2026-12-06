package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	apperrors "minigo/internal/domain/errors"
)

// CheckUpdateResult checks the result of an update operation and returns appropriate error
func CheckUpdateResult(result sql.Result, err error) error {
	if err != nil {
		return ConvertError(err)
	}
	if result == nil {
		return apperrors.NewSystemError("DB_001", "数据库操作失败", nil)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return ConvertError(err)
	}
	if rowsAffected == 0 {
		return apperrors.ErrResourceNotFound
	}
	return nil
}

// CheckDeleteResult checks the result of a delete operation and returns appropriate error
func CheckDeleteResult(result sql.Result, err error) error {
	if err != nil {
		return ConvertError(err)
	}
	if result == nil {
		return apperrors.NewSystemError("DB_001", "数据库操作失败", nil)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return ConvertError(err)
	}
	if rowsAffected == 0 {
		return apperrors.ErrResourceNotFound
	}
	return nil
}

// Now returns current time for consistent timestamp management
func Now() time.Time {
	return time.Now()
}

// ConvertError 转换数据库错误为应用错误
func ConvertError(err error) error {
	if err == nil {
		return nil
	}

	if apperrors.IsAppError(err) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return apperrors.WrapSystemError(err, "DB_001", "数据库操作失败")
	}

	// 将sql.ErrNoRows转换为NotFound错误
	if errors.Is(err, sql.ErrNoRows) {
		return apperrors.ErrResourceNotFound
	}

	// PostgreSQL server messages may contain values from the rejected row.
	// Inspect SQLSTATE without logging SQL text, parameter values or details.
	var pgErr interface{ Field(byte) string }
	if errors.As(err, &pgErr) {
		state := pgErr.Field('C')
		if state == "23505" {
			return apperrors.ErrDuplicateResource
		}
		slog.Error("数据库错误", "sqlstate", state)
	} else {
		slog.Error("数据库错误", "error_type", fmt.Sprintf("%T", err))
	}

	// Keep the cause for errors.Is/As while exposing only a stable public error.
	return apperrors.WrapSystemError(err, "DB_001", "数据库操作失败")
}

// ConvertQueryError 转换查询错误
func ConvertQueryError(err error) error {
	return ConvertError(err)
}

// ConvertExecError 转换执行错误
func ConvertExecError(err error) error {
	return ConvertError(err)
}
