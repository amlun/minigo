package dto

import (
	"bytes"
	"encoding/json"
	"fmt"

	domainrepo "minigo/internal/domain/repository"
)

// NoteCreateRequest takes mutable fields only; the authenticated user owns the note.
type NoteCreateRequest struct {
	Title     string `json:"title" binding:"required,max=200"`
	Content   string `json:"content" binding:"max=10000"`
	Completed bool   `json:"completed"`
}

// NoteUpdateRequest implements PATCH: nil means an omitted field. The mutable
// fields are not nullable; content="" clears the body and completed=false is an
// explicit update.
type NoteUpdateRequest struct {
	Title     *string `json:"title" binding:"omitempty,max=200"`
	Content   *string `json:"content" binding:"omitempty,max=10000"`
	Completed *bool   `json:"completed"`
}

func (r *NoteUpdateRequest) UnmarshalJSON(data []byte) error {
	// Decode raw fields with the same case-insensitive matching as encoding/json.
	// Plain pointers would silently treat an explicit JSON null as omission.
	var fields struct {
		Title     json.RawMessage `json:"title"`
		Content   json.RawMessage `json:"content"`
		Completed json.RawMessage `json:"completed"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, field := range []struct {
		name  string
		value json.RawMessage
	}{{"title", fields.Title}, {"content", fields.Content}, {"completed", fields.Completed}} {
		if bytes.Equal(bytes.TrimSpace(field.value), []byte("null")) {
			return fmt.Errorf("note patch field %s must not be null", field.name)
		}
	}
	type patch NoteUpdateRequest
	var decoded patch
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = NoteUpdateRequest(decoded)
	return nil
}

type NoteListRequest struct {
	PageSortRequest
	Keyword   string `form:"keyword" binding:"max=200"`
	Completed *bool  `form:"completed"`
}

// Params maps JSON-facing timestamps to the repository's allowlisted columns.
func (r *NoteListRequest) Params() domainrepo.NoteListParams {
	sortBy := r.SortBy
	switch sortBy {
	case "createdAt":
		sortBy = "created_at"
	case "updatedAt":
		sortBy = "updated_at"
	}
	return domainrepo.NoteListParams{
		Keyword: r.Keyword, Completed: r.Completed,
		Page: r.GetPage(), PageSize: r.GetPageSize(),
		SortBy: sortBy, SortOrder: string(r.SortOrder),
	}
}
