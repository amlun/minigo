package service

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"minigo/internal/domain/entity"
	apperrors "minigo/internal/domain/errors"
	domainrepo "minigo/internal/domain/repository"
	"minigo/internal/infrastructure/id"
)

// ErrNoteNotFound deliberately covers missing, deleted and differently owned notes.
var ErrNoteNotFound = apperrors.NewNotFoundError("NOTE_NOT_FOUND", "笔记不存在")

// NoteService demonstrates owner-scoped CRUD without depending on a concrete ORM.
type NoteService struct {
	repo      domainrepo.NoteRepository
	txManager interface {
		InTx(context.Context, func(context.Context) error) error
	}
}

func NewNoteService(repo domainrepo.NoteRepository, txManager interface {
	InTx(context.Context, func(context.Context) error) error
}) *NoteService {
	return &NoteService{repo: repo, txManager: txManager}
}

type CreateNoteParams struct {
	Title     string
	Content   string
	Completed bool
}

// UpdateNoteParams distinguishes an omitted field from its empty/false value.
type UpdateNoteParams struct {
	Title     *string
	Content   *string
	Completed *bool
}

func (s *NoteService) Create(ctx context.Context, ownerID int64, params CreateNoteParams) (*entity.Note, error) {
	if err := validateNoteIdentity(ownerID, 0, false); err != nil {
		return nil, err
	}
	title, err := validateNoteTitle(params.Title)
	if err != nil {
		return nil, err
	}
	if err := validateNoteContent(params.Content); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	note := &entity.Note{
		ID: id.NextID(), OwnerID: ownerID, Title: title, Content: params.Content,
		Completed: params.Completed, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.repo.Create(ctx, note); err != nil {
		return nil, err
	}
	return note, nil
}

func (s *NoteService) List(ctx context.Context, ownerID int64, params domainrepo.NoteListParams) ([]entity.Note, int, error) {
	if err := validateNoteIdentity(ownerID, 0, false); err != nil {
		return nil, 0, err
	}
	params, err := domainrepo.NormalizeNoteListParams(params)
	if err != nil {
		return nil, 0, err
	}
	notes, total, err := s.repo.List(ctx, ownerID, params)
	if err != nil {
		return nil, 0, err
	}
	if notes == nil {
		notes = make([]entity.Note, 0)
	}
	return notes, total, nil
}

func (s *NoteService) Get(ctx context.Context, ownerID, noteID int64) (*entity.Note, error) {
	if err := validateNoteIdentity(ownerID, noteID, true); err != nil {
		return nil, err
	}
	note, err := s.repo.GetByID(ctx, ownerID, noteID)
	if err != nil {
		return nil, noteRepositoryError(err)
	}
	if !noteBelongsTo(note, ownerID, noteID) {
		return nil, ErrNoteNotFound
	}
	return note, nil
}

// Update locks and reads the owner's current row before applying a partial patch.
func (s *NoteService) Update(ctx context.Context, ownerID, noteID int64, params UpdateNoteParams) (*entity.Note, error) {
	if err := validateNoteIdentity(ownerID, noteID, true); err != nil {
		return nil, err
	}
	if params.Title == nil && params.Content == nil && params.Completed == nil {
		return nil, apperrors.NewValidationError("NOTE_EMPTY_PATCH", "至少提供一个需要更新的字段")
	}
	if params.Title != nil {
		title, err := validateNoteTitle(*params.Title)
		if err != nil {
			return nil, err
		}
		params.Title = &title
	}
	if params.Content != nil {
		if err := validateNoteContent(*params.Content); err != nil {
			return nil, err
		}
	}
	if s.txManager == nil {
		return nil, apperrors.NewSystemError("NOTE_TRANSACTION_REQUIRED", "笔记事务管理器未配置", nil)
	}
	var updated *entity.Note
	err := s.txManager.InTx(ctx, func(txCtx context.Context) error {
		current, err := s.repo.GetForUpdate(txCtx, ownerID, noteID)
		if err != nil {
			return noteRepositoryError(err)
		}
		if !noteBelongsTo(current, ownerID, noteID) {
			return ErrNoteNotFound
		}
		// Keep the caller's loaded model unchanged when persistence or commit fails.
		note := *current
		if params.Title != nil {
			note.Title = *params.Title
		}
		if params.Content != nil {
			note.Content = *params.Content
		}
		if params.Completed != nil {
			note.Completed = *params.Completed
		}
		note.UpdatedAt = time.Now().UTC()
		if err := s.repo.Update(txCtx, ownerID, &note); err != nil {
			return noteRepositoryError(err)
		}
		updated = &note
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func (s *NoteService) Delete(ctx context.Context, ownerID, noteID int64) error {
	if err := validateNoteIdentity(ownerID, noteID, true); err != nil {
		return err
	}
	return noteRepositoryError(s.repo.Delete(ctx, ownerID, noteID))
}

func validateNoteIdentity(ownerID, noteID int64, requireNoteID bool) error {
	if ownerID <= 0 {
		return apperrors.ErrUnauthorized
	}
	if requireNoteID && noteID <= 0 {
		return apperrors.ErrInvalidParams
	}
	return nil
}

func validateNoteTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if !utf8.ValidString(title) || strings.ContainsRune(title, '\x00') || title == "" || utf8.RuneCountInString(title) > entity.NoteTitleMaxLength {
		return "", apperrors.NewValidationError("NOTE_INVALID_TITLE", "标题必须为1至200个字符，且不能包含空字符")
	}
	return title, nil
}

func validateNoteContent(content string) error {
	if !utf8.ValidString(content) || strings.ContainsRune(content, '\x00') || utf8.RuneCountInString(content) > entity.NoteContentMaxLength {
		return apperrors.NewValidationError("NOTE_INVALID_CONTENT", "正文不能超过10000个字符，且不能包含空字符")
	}
	return nil
}

func noteBelongsTo(note *entity.Note, ownerID, noteID int64) bool {
	return note != nil && note.OwnerID == ownerID && note.ID == noteID && note.DeletedAt == nil
}

func noteRepositoryError(err error) error {
	if errors.Is(err, apperrors.ErrResourceNotFound) {
		return ErrNoteNotFound
	}
	return err
}
