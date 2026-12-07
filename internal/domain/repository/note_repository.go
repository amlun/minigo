package repository

import (
	"context"

	"minigo/internal/domain/entity"
)

// NoteListParams is shared by the application and persistence layers. SortBy
// uses database field names, restricted by NormalizeNoteListParams.
type NoteListParams struct {
	Keyword   string
	Completed *bool
	Page      int
	PageSize  int
	SortBy    string
	SortOrder string
}

// NoteRepository requires an authenticated owner for every read and mutation.
// A missing, deleted or differently owned note must all return not found.
type NoteRepository interface {
	Create(ctx context.Context, note *entity.Note) error
	GetByID(ctx context.Context, ownerID, noteID int64) (*entity.Note, error)
	GetForUpdate(ctx context.Context, ownerID, noteID int64) (*entity.Note, error)
	Update(ctx context.Context, ownerID int64, note *entity.Note) error
	Delete(ctx context.Context, ownerID, noteID int64) error
	List(ctx context.Context, ownerID int64, params NoteListParams) ([]entity.Note, int, error)
}
