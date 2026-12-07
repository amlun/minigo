package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"minigo/internal/domain/entity"
	apperrors "minigo/internal/domain/errors"
	domainrepo "minigo/internal/domain/repository"
	"minigo/internal/infrastructure/dbctx"

	"github.com/uptrace/bun"
)

type noteRepoStub struct {
	domainrepo.NoteRepository
	create func(context.Context, *entity.Note) error
	get    func(context.Context, int64, int64) (*entity.Note, error)
	lock   func(context.Context, int64, int64) (*entity.Note, error)
	update func(context.Context, int64, *entity.Note) error
	delete func(context.Context, int64, int64) error
	list   func(context.Context, int64, domainrepo.NoteListParams) ([]entity.Note, int, error)
}

func (r noteRepoStub) Create(ctx context.Context, n *entity.Note) error { return r.create(ctx, n) }
func (r noteRepoStub) GetByID(ctx context.Context, owner, id int64) (*entity.Note, error) {
	return r.get(ctx, owner, id)
}
func (r noteRepoStub) GetForUpdate(ctx context.Context, owner, id int64) (*entity.Note, error) {
	return r.lock(ctx, owner, id)
}
func (r noteRepoStub) Update(ctx context.Context, owner int64, n *entity.Note) error {
	return r.update(ctx, owner, n)
}
func (r noteRepoStub) Delete(ctx context.Context, owner, id int64) error {
	return r.delete(ctx, owner, id)
}
func (r noteRepoStub) List(ctx context.Context, owner int64, p domainrepo.NoteListParams) ([]entity.Note, int, error) {
	return r.list(ctx, owner, p)
}

func notePtr[T any](v T) *T { return &v }

func TestNoteCreateValidationAndPersistence(t *testing.T) {
	for _, tt := range []struct{ name, title, content string }{
		{name: "blank title", title: " \t\n "},
		{name: "long title", title: strings.Repeat("界", 201)},
		{name: "invalid title utf8", title: string([]byte{0xff})},
		{name: "nul title", title: "a\x00b"},
		{name: "long content", title: "ok", content: strings.Repeat("文", 10001)},
		{name: "invalid content utf8", title: "ok", content: string([]byte{0xff})},
		{name: "nul content", title: "ok", content: "a\x00b"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Any repository call would panic: invalid writes must be rejected first.
			svc := NewNoteService(noteRepoStub{}, nil)
			n, err := svc.Create(context.Background(), 7, CreateNoteParams{Title: tt.title, Content: tt.content})
			appErr, ok := apperrors.AsAppError(err)
			if n != nil || !ok || appErr.Type != apperrors.ValidationError {
				t.Fatalf("invalid note accepted: note=%#v err=%v", n, err)
			}
		})
	}
	for _, failure := range []error{nil, apperrors.ErrDuplicateResource, errors.New("write failed")} {
		t.Run(fmt.Sprint(failure), func(t *testing.T) {
			ctx := context.WithValue(context.Background(), noteContextKey{}, "request")
			before := time.Now().UTC()
			var saved *entity.Note
			svc := NewNoteService(noteRepoStub{create: func(got context.Context, n *entity.Note) error {
				if got != ctx || n.ID <= 0 || n.OwnerID != 7 || n.Title != "笔记" || n.Content != "" || !n.Completed || n.CreatedAt.Before(before) || !n.CreatedAt.Equal(n.UpdatedAt) {
					t.Fatalf("incorrect persisted note: %#v", n)
				}
				saved = n
				return failure
			}}, nil)
			n, err := svc.Create(ctx, 7, CreateNoteParams{Title: "  笔记 \n", Completed: true})
			if failure != nil {
				if n != nil || !errors.Is(err, failure) {
					t.Fatalf("create lost failure: note=%#v err=%v", n, err)
				}
			} else if err != nil || n != saved {
				t.Fatalf("create failed: note=%#v err=%v", n, err)
			}
		})
	}
}

type noteContextKey struct{}

func TestNoteIdentityValidationBeforeRepository(t *testing.T) {
	svc := NewNoteService(noteRepoStub{}, nil)
	for _, owner := range []int64{0, -1} {
		_, e1 := svc.Create(context.Background(), owner, CreateNoteParams{Title: "a"})
		_, _, e2 := svc.List(context.Background(), owner, domainrepo.NoteListParams{})
		_, e3 := svc.Get(context.Background(), owner, 1)
		_, e4 := svc.Update(context.Background(), owner, 1, UpdateNoteParams{Completed: notePtr(false)})
		e5 := svc.Delete(context.Background(), owner, 1)
		for _, err := range []error{e1, e2, e3, e4, e5} {
			if !errors.Is(err, apperrors.ErrUnauthorized) {
				t.Fatalf("owner %d accepted: %v", owner, err)
			}
		}
	}
	for _, id := range []int64{0, -1} {
		_, e1 := svc.Get(context.Background(), 7, id)
		_, e2 := svc.Update(context.Background(), 7, id, UpdateNoteParams{Completed: notePtr(false)})
		e3 := svc.Delete(context.Background(), 7, id)
		for _, err := range []error{e1, e2, e3} {
			if !errors.Is(err, apperrors.ErrInvalidParams) {
				t.Fatalf("id %d accepted: %v", id, err)
			}
		}
	}
}

func TestNoteReadAndUpdateHideMissingForeignAndDeletedRows(t *testing.T) {
	now := time.Now()
	for _, tt := range []struct {
		name string
		note *entity.Note
		err  error
	}{
		{name: "nil row"},
		{name: "missing", err: apperrors.ErrResourceNotFound},
		{name: "wrapped missing", err: fmt.Errorf("lookup: %w", apperrors.ErrResourceNotFound)},
		{name: "foreign owner", note: &entity.Note{ID: 12, OwnerID: 8}},
		{name: "wrong id", note: &entity.Note{ID: 13, OwnerID: 7}},
		{name: "deleted", note: &entity.Note{ID: 12, OwnerID: 7, DeletedAt: &now}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			manager, state := userServiceTxManager(t)
			lookup := func(_ context.Context, owner, id int64) (*entity.Note, error) {
				if owner != 7 || id != 12 {
					t.Fatalf("identity lost: %d/%d", owner, id)
				}
				return tt.note, tt.err
			}
			svc := NewNoteService(noteRepoStub{get: lookup, lock: lookup}, manager)
			n, err := svc.Get(context.Background(), 7, 12)
			if n != nil || !errors.Is(err, ErrNoteNotFound) {
				t.Fatalf("read disclosed row: %#v %v", n, err)
			}
			n, err = svc.Update(context.Background(), 7, 12, UpdateNoteParams{Completed: notePtr(false)})
			if n != nil || !errors.Is(err, ErrNoteNotFound) || state.commits != 0 || state.rollbacks != 1 {
				t.Fatalf("update disclosed row or did not rollback: %#v %v tx=%#v", n, err, state)
			}
		})
	}
}

func TestNoteUpdateUsesTransactionContextAndPreservesOmittedFields(t *testing.T) {
	for _, patch := range []struct {
		name           string
		params         UpdateNoteParams
		title, content string
		completed      bool
	}{
		{name: "false and empty content", params: UpdateNoteParams{Content: notePtr(""), Completed: notePtr(false)}, title: "original", content: "", completed: false},
		{name: "trim title only", params: UpdateNoteParams{Title: notePtr("  updated  ")}, title: "updated", content: "body", completed: true},
	} {
		t.Run(patch.name, func(t *testing.T) {
			manager, state := userServiceTxManager(t)
			created := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
			original := entity.Note{ID: 12, OwnerID: 7, Title: "original", Content: "body", Completed: true, CreatedAt: created, UpdatedAt: created}
			current := original
			ctx := context.WithValue(context.Background(), noteContextKey{}, "request")
			var lockedCtx context.Context
			var persisted *entity.Note
			svc := NewNoteService(noteRepoStub{
				lock: func(got context.Context, owner, id int64) (*entity.Note, error) {
					if got.Value(noteContextKey{}) != "request" || owner != 7 || id != 12 {
						t.Fatal("request context or owner lost")
					}
					if _, ok := dbctx.FromCtx(got, nil).(bun.Tx); !ok {
						t.Fatal("row lock is outside transaction")
					}
					lockedCtx = got
					return &current, nil
				},
				update: func(got context.Context, owner int64, n *entity.Note) error {
					if got != lockedCtx || owner != 7 || n == &current || n.Title != patch.title || n.Content != patch.content || n.Completed != patch.completed || n.ID != original.ID || n.OwnerID != original.OwnerID || !n.CreatedAt.Equal(created) || !n.UpdatedAt.After(created) {
						t.Fatalf("incorrect partial update: %#v", n)
					}
					persisted = n
					return nil
				},
			}, manager)
			n, err := svc.Update(ctx, 7, 12, patch.params)
			if err != nil || n != persisted || current != original || state.commits != 1 || state.rollbacks != 0 {
				t.Fatalf("incorrect commit/model semantics: note=%#v err=%v tx=%#v", n, err, state)
			}
		})
	}
}

func TestNoteUpdateValidationBeforeTransaction(t *testing.T) {
	for _, params := range []UpdateNoteParams{
		{}, {Title: notePtr("")}, {Title: notePtr(" \n")}, {Title: notePtr(strings.Repeat("界", 201))},
		{Content: notePtr(strings.Repeat("文", 10001))}, {Content: notePtr("\x00")},
	} {
		svc := NewNoteService(noteRepoStub{}, nil)
		if n, err := svc.Update(context.Background(), 7, 12, params); n != nil || err == nil {
			t.Fatalf("invalid patch accepted: %#v %v", n, err)
		}
	}
	svc := NewNoteService(noteRepoStub{}, nil)
	_, err := svc.Update(context.Background(), 7, 12, UpdateNoteParams{Completed: notePtr(false)})
	appErr, ok := apperrors.AsAppError(err)
	if !ok || appErr.Code != "NOTE_TRANSACTION_REQUIRED" {
		t.Fatalf("missing transaction manager accepted: %v", err)
	}
}

func TestNoteUpdateFailureRollsBackAndDoesNotMutateLoadedNote(t *testing.T) {
	failure := errors.New("database unavailable")
	for _, tt := range []struct {
		name                    string
		readErr, writeErr, want error
	}{
		{name: "read failure", readErr: failure, want: failure},
		{name: "write failure", writeErr: failure, want: failure},
		{name: "title conflict", writeErr: apperrors.ErrDuplicateResource, want: apperrors.ErrDuplicateResource},
		{name: "missing at write", writeErr: apperrors.ErrResourceNotFound, want: ErrNoteNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			manager, state := userServiceTxManager(t)
			original := entity.Note{ID: 12, OwnerID: 7, Title: "original", Content: "body", Completed: true}
			current := original
			svc := NewNoteService(noteRepoStub{
				lock:   func(context.Context, int64, int64) (*entity.Note, error) { return &current, tt.readErr },
				update: func(context.Context, int64, *entity.Note) error { return tt.writeErr },
			}, manager)
			n, err := svc.Update(context.Background(), 7, 12, UpdateNoteParams{Title: notePtr("changed")})
			if n != nil || !errors.Is(err, tt.want) || current != original || state.commits != 0 || state.rollbacks != 1 {
				t.Fatalf("failure/model/rollback lost: note=%#v err=%v tx=%#v", n, err, state)
			}
		})
	}
}

type noteCommitFailure struct{ err error }

func (m noteCommitFailure) InTx(ctx context.Context, fn func(context.Context) error) error {
	if err := fn(ctx); err != nil {
		return err
	}
	return m.err
}

func TestNoteUpdateDoesNotReturnUncommittedModel(t *testing.T) {
	failure := errors.New("commit failed")
	original := entity.Note{ID: 12, OwnerID: 7, Title: "original"}
	current := original
	svc := NewNoteService(noteRepoStub{
		lock:   func(context.Context, int64, int64) (*entity.Note, error) { return &current, nil },
		update: func(context.Context, int64, *entity.Note) error { return nil },
	}, noteCommitFailure{failure})
	n, err := svc.Update(context.Background(), 7, 12, UpdateNoteParams{Title: notePtr("changed")})
	if n != nil || !errors.Is(err, failure) || current != original {
		t.Fatalf("uncommitted data returned: %#v %v", n, err)
	}
}

func TestNoteListNormalizationAndErrors(t *testing.T) {
	ctx := context.WithValue(context.Background(), noteContextKey{}, "request")
	svc := NewNoteService(noteRepoStub{list: func(got context.Context, owner int64, p domainrepo.NoteListParams) ([]entity.Note, int, error) {
		if got != ctx || owner != 7 || p.Keyword != "key" || p.Completed == nil || *p.Completed || p.Page != 1 || p.PageSize != 100 || p.SortBy != "created_at" || p.SortOrder != "desc" {
			t.Fatalf("incorrect normalized list: %#v", p)
		}
		return nil, 0, nil
	}}, nil)
	notes, total, err := svc.List(ctx, 7, domainrepo.NoteListParams{Keyword: " key ", Completed: notePtr(false), PageSize: 1000})
	if err != nil || total != 0 || notes == nil || len(notes) != 0 {
		t.Fatalf("empty list should be []: %#v %d %v", notes, total, err)
	}
	for _, params := range []domainrepo.NoteListParams{
		{SortBy: "id; DROP TABLE notes"}, {SortOrder: "desc nulls first"},
		{Keyword: strings.Repeat("界", 201)}, {Keyword: "\x00"}, {Keyword: string([]byte{0xff})},
	} {
		if n, total, err := NewNoteService(noteRepoStub{}, nil).List(ctx, 7, params); n != nil || total != 0 || err == nil {
			t.Fatalf("invalid list accepted: %#v", params)
		}
	}
	failure := errors.New("list failed")
	svc = NewNoteService(noteRepoStub{list: func(context.Context, int64, domainrepo.NoteListParams) ([]entity.Note, int, error) {
		return []entity.Note{{ID: 1}}, 1, failure
	}}, nil)
	if n, total, err := svc.List(ctx, 7, domainrepo.NoteListParams{}); n != nil || total != 0 || !errors.Is(err, failure) {
		t.Fatalf("failed list returned partial result: %#v %d %v", n, total, err)
	}
}

func TestNoteDeleteMapsMissingAndPreservesFailure(t *testing.T) {
	failure := errors.New("delete failed")
	for _, tt := range []struct{ repoErr, want error }{
		{}, {repoErr: apperrors.ErrResourceNotFound, want: ErrNoteNotFound}, {repoErr: failure, want: failure},
	} {
		ctx := context.Background()
		svc := NewNoteService(noteRepoStub{delete: func(got context.Context, owner, id int64) error {
			if got != ctx || owner != 7 || id != 12 {
				t.Fatal("delete identity/context lost")
			}
			return tt.repoErr
		}}, nil)
		if err := svc.Delete(ctx, 7, 12); !errors.Is(err, tt.want) {
			t.Fatalf("delete error misclassified: %v", err)
		}
	}
}
