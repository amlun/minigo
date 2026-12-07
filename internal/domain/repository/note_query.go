package repository

import (
	"strings"
	"unicode/utf8"

	"minigo/internal/domain/entity"
	apperrors "minigo/internal/domain/errors"
)

// NormalizeNoteListParams provides one allowlist for both service and direct
// repository callers. Column names are never accepted as arbitrary SQL.
func NormalizeNoteListParams(params NoteListParams) (NoteListParams, error) {
	params.Keyword = strings.TrimSpace(params.Keyword)
	if !utf8.ValidString(params.Keyword) || strings.ContainsRune(params.Keyword, '\x00') || utf8.RuneCountInString(params.Keyword) > entity.NoteKeywordMaxLength {
		return params, apperrors.NewValidationError("NOTE_INVALID_KEYWORD", "搜索关键词不能超过200个字符")
	}
	if params.Page <= 0 {
		params.Page = 1
	}
	if params.PageSize <= 0 {
		params.PageSize = 10
	}
	if params.PageSize > 100 {
		params.PageSize = 100
	}
	if params.SortBy == "" {
		params.SortBy = "created_at"
	}
	switch params.SortBy {
	case "id", "title", "completed", "created_at", "updated_at":
	default:
		return params, apperrors.NewValidationError("NOTE_INVALID_SORT", "不支持的笔记排序字段")
	}
	if params.SortOrder == "" {
		params.SortOrder = "desc"
	}
	params.SortOrder = strings.ToLower(params.SortOrder)
	if params.SortOrder != "asc" && params.SortOrder != "desc" {
		return params, apperrors.NewValidationError("NOTE_INVALID_SORT", "排序方向必须是asc或desc")
	}
	return params, nil
}
