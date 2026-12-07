package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	appsvc "minigo/internal/application/service"
	"minigo/internal/domain/entity"
	apperrors "minigo/internal/domain/errors"
	domainrepo "minigo/internal/domain/repository"
	"minigo/internal/interfaces/middleware"

	"github.com/gin-gonic/gin"
)

// The in-memory double checks the HTTP/service contract; generated SQL and real
// database behavior are covered separately in repository tests.
type handlerNoteRepo struct {
	domainrepo.NoteRepository
	notes      map[int64]entity.Note
	writeErr   error
	readErr    error
	calls      int
	listParams domainrepo.NoteListParams
	listOwner  int64
}

func (r *handlerNoteRepo) Create(_ context.Context, n *entity.Note) error {
	r.calls++
	if r.writeErr != nil {
		return r.writeErr
	}
	for _, current := range r.notes {
		if current.OwnerID == n.OwnerID && current.Title == n.Title && current.DeletedAt == nil {
			return apperrors.ErrDuplicateResource
		}
	}
	r.notes[n.ID] = *n
	return nil
}
func (r *handlerNoteRepo) GetByID(_ context.Context, owner, id int64) (*entity.Note, error) {
	r.calls++
	if r.readErr != nil {
		return nil, r.readErr
	}
	n, ok := r.notes[id]
	if !ok || n.OwnerID != owner || n.DeletedAt != nil {
		return nil, apperrors.ErrResourceNotFound
	}
	return &n, nil
}

type handlerNoteTxKey struct{}

func (r *handlerNoteRepo) GetForUpdate(ctx context.Context, owner, id int64) (*entity.Note, error) {
	if ctx.Value(handlerNoteTxKey{}) != true {
		return nil, errors.New("missing transaction context")
	}
	return r.GetByID(ctx, owner, id)
}
func (r *handlerNoteRepo) Update(ctx context.Context, owner int64, n *entity.Note) error {
	r.calls++
	if ctx.Value(handlerNoteTxKey{}) != true {
		return errors.New("missing transaction context")
	}
	if r.writeErr != nil {
		return r.writeErr
	}
	for _, current := range r.notes {
		if current.ID != n.ID && current.OwnerID == owner && current.Title == n.Title && current.DeletedAt == nil {
			return apperrors.ErrDuplicateResource
		}
	}
	r.notes[n.ID] = *n
	return nil
}
func (r *handlerNoteRepo) Delete(_ context.Context, owner, id int64) error {
	r.calls++
	if r.writeErr != nil {
		return r.writeErr
	}
	n, ok := r.notes[id]
	if !ok || n.OwnerID != owner || n.DeletedAt != nil {
		return apperrors.ErrResourceNotFound
	}
	now := time.Now().UTC()
	n.DeletedAt = &now
	r.notes[id] = n
	return nil
}
func (r *handlerNoteRepo) List(_ context.Context, owner int64, p domainrepo.NoteListParams) ([]entity.Note, int, error) {
	r.calls++
	r.listOwner = owner
	r.listParams = p
	if r.readErr != nil {
		return nil, 0, r.readErr
	}
	return nil, 0, nil
}

type handlerNoteTx struct{}

func (handlerNoteTx) InTx(ctx context.Context, fn func(context.Context) error) error {
	return fn(context.WithValue(ctx, handlerNoteTxKey{}, true))
}

func noteHTTPRouter(t *testing.T, repo *handlerNoteRepo) *gin.Engine {
	t.Helper()
	router := gin.New()
	router.Use(middleware.ErrorHandlerMiddleware())
	h := NewNoteHandler(appsvc.NewNoteService(repo, handlerNoteTx{}))
	h.Register(router.Group("/api"), func(c *gin.Context) {
		owner, err := strconv.ParseInt(c.GetHeader("X-Test-Owner"), 10, 64)
		if err == nil {
			c.Set("user_id", owner)
		}
	})
	return router
}

type noteHTTPResult struct {
	Success bool            `json:"success"`
	Code    string          `json:"code"`
	Data    json.RawMessage `json:"data"`
}

func noteHTTPRequest(t *testing.T, router http.Handler, owner int64, method, path, body string, status int) (noteHTTPResult, *httptest.ResponseRecorder) {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if owner != 0 {
		request.Header.Set("X-Test-Owner", strconv.FormatInt(owner, 10))
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	var result noteHTTPResult
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
		t.Fatalf("non-JSON response: status=%d body=%s err=%v", recorder.Code, recorder.Body.String(), err)
	}
	if recorder.Code != status || result.Success != (status == http.StatusOK) {
		t.Fatalf("unexpected HTTP result: status=%d want=%d body=%s", recorder.Code, status, recorder.Body.String())
	}
	if recorder.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("note response is cacheable: %v", recorder.Header())
	}
	return result, recorder
}
func noteHTTPDecode(t *testing.T, result noteHTTPResult) entity.Note {
	t.Helper()
	var note entity.Note
	if err := json.Unmarshal(result.Data, &note); err != nil {
		t.Fatal(err)
	}
	return note
}

func TestNoteHTTPCRUDOwnerIsolationConflictAndSoftDelete(t *testing.T) {
	repo := &handlerNoteRepo{notes: make(map[int64]entity.Note)}
	router := noteHTTPRouter(t, repo)
	created, recorder := noteHTTPRequest(t, router, 7, http.MethodPost, "/api/notes", `{"title":"  first  ","content":"body","completed":true,"ownerId":"8","id":"1"}`, http.StatusOK)
	n := noteHTTPDecode(t, created)
	if n.ID <= 0 || n.ID == 1 || n.OwnerID != 7 || n.Title != "first" || !n.Completed {
		t.Fatalf("client overrode ownership or invalid created model: %#v", n)
	}
	if strings.Contains(recorder.Body.String(), "deletedAt") || strings.Contains(recorder.Body.String(), "password") || !strings.Contains(recorder.Body.String(), `"id":"`) || !strings.Contains(recorder.Body.String(), `"ownerId":"7"`) {
		t.Fatalf("unsafe note representation: %s", recorder.Body.String())
	}
	path := fmt.Sprintf("/api/notes/%d", n.ID)
	get, _ := noteHTTPRequest(t, router, 7, http.MethodGet, path, "", http.StatusOK)
	if got := noteHTTPDecode(t, get); got != n {
		t.Fatalf("read does not match create: %#v", got)
	}
	for _, method := range []string{http.MethodGet, http.MethodPatch, http.MethodDelete} {
		body := ""
		if method == http.MethodPatch {
			body = `{"title":"stolen"}`
		}
		result, _ := noteHTTPRequest(t, router, 8, method, path, body, http.StatusNotFound)
		if result.Code != "NOTE_NOT_FOUND" {
			t.Fatalf("foreign resource disclosed: %#v", result)
		}
	}
	if current := repo.notes[n.ID]; current != n {
		t.Fatal("foreign request mutated note")
	}
	noteHTTPRequest(t, router, 7, http.MethodPost, "/api/notes", `{"title":"first"}`, http.StatusConflict)
	// Uniqueness is scoped to the authenticated owner.
	noteHTTPRequest(t, router, 8, http.MethodPost, "/api/notes", `{"title":"first"}`, http.StatusOK)
	second, _ := noteHTTPRequest(t, router, 7, http.MethodPost, "/api/notes", `{"title":"second"}`, http.StatusOK)
	secondNote := noteHTTPDecode(t, second)
	conflict, _ := noteHTTPRequest(t, router, 7, http.MethodPatch, fmt.Sprintf("/api/notes/%d", secondNote.ID), `{"title":"first"}`, http.StatusConflict)
	if conflict.Code != "NOTE_TITLE_EXISTS" || repo.notes[secondNote.ID].Title != "second" {
		t.Fatal("conflicting update changed stored title")
	}
	patched, _ := noteHTTPRequest(t, router, 7, http.MethodPatch, path, `{"content":"","completed":false}`, http.StatusOK)
	p := noteHTTPDecode(t, patched)
	if p.Title != "first" || p.Content != "" || p.Completed || !p.CreatedAt.Equal(n.CreatedAt) || p.UpdatedAt.Before(n.UpdatedAt) {
		t.Fatalf("PATCH lost false/empty/omitted semantics: %#v", p)
	}
	noteHTTPRequest(t, router, 7, http.MethodDelete, path, "", http.StatusOK)
	if repo.notes[n.ID].DeletedAt == nil {
		t.Fatal("delete was not soft")
	}
	for _, method := range []string{http.MethodGet, http.MethodPatch, http.MethodDelete} {
		body := ""
		if method == http.MethodPatch {
			body = `{"completed":true}`
		}
		noteHTTPRequest(t, router, 7, method, path, body, http.StatusNotFound)
	}
	// Soft deletion releases the partial unique index's title.
	noteHTTPRequest(t, router, 7, http.MethodPost, "/api/notes", `{"title":"first"}`, http.StatusOK)
}

func TestNoteHTTPRejectsMissingIdentityBeforeBinding(t *testing.T) {
	router := noteHTTPRouter(t, nil)
	for _, tt := range []struct{ method, path string }{
		{http.MethodPost, "/api/notes"}, {http.MethodGet, "/api/notes"}, {http.MethodGet, "/api/notes/12"}, {http.MethodPatch, "/api/notes/12"}, {http.MethodDelete, "/api/notes/12"},
	} {
		_, recorder := noteHTTPRequest(t, router, 0, tt.method, tt.path, `not JSON`, http.StatusUnauthorized)
		if recorder.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Fatal("missing authentication challenge")
		}
	}
}

func TestNoteHTTPDefaultRegistrationRequiresBearerAuth(t *testing.T) {
	router := gin.New()
	NewNoteHandler(nil).Register(router.Group("/api"))
	for _, path := range []string{"/api/notes", "/api/notes/12"} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusUnauthorized || recorder.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("registration bypassed default JWT authentication: %d %s", recorder.Code, recorder.Body.String())
		}
	}
}

func TestNoteHTTPInvalidInputDoesNotReachRepository(t *testing.T) {
	repo := &handlerNoteRepo{notes: make(map[int64]entity.Note)}
	router := noteHTTPRouter(t, repo)
	for _, tt := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/notes", `{"title":" \n "}`},
		{http.MethodPost, "/api/notes", `{"title":"a\u0000b"}`},
		{http.MethodPost, "/api/notes", `{"title":123}`},
		{http.MethodPost, "/api/notes", `{"title":"private-note",`},
		{http.MethodPost, "/api/notes", `{"title":"ok","completed":"false"}`},
		{http.MethodPatch, "/api/notes/12", `{}`},
		{http.MethodPatch, "/api/notes/12", `{"title":""}`},
		{http.MethodPatch, "/api/notes/12", `{"title":null,"content":null,"completed":null}`},
		{http.MethodPatch, "/api/notes/12", `{"title":null,"completed":false}`},
		{http.MethodPatch, "/api/notes/12", `{"content":null,"completed":false}`},
		{http.MethodPatch, "/api/notes/12", `{"completed":null,"content":""}`},
		{http.MethodPatch, "/api/notes/12", `{"Content":null,"completed":false}`},
		{http.MethodPatch, "/api/notes/12", `{"completed":"false"}`},
		{http.MethodGet, "/api/notes/0", ""}, {http.MethodGet, "/api/notes/-1", ""},
		{http.MethodDelete, "/api/notes/9223372036854775808", ""},
		{http.MethodGet, "/api/notes?completed=maybe", ""},
		{http.MethodGet, "/api/notes?page=-1", ""}, {http.MethodGet, "/api/notes?page=invalid", ""},
		{http.MethodGet, "/api/notes?pageSize=-1", ""},
		{http.MethodGet, "/api/notes?sortBy=owner_id", ""},
		{http.MethodGet, "/api/notes?sortOrder=desc%20nulls%20first", ""},
	} {
		_, recorder := noteHTTPRequest(t, router, 7, tt.method, tt.path, tt.body, http.StatusBadRequest)
		if strings.Contains(recorder.Body.String(), "private-note") {
			t.Fatal("invalid JSON echoed note contents")
		}
	}
	if repo.calls != 0 {
		t.Fatalf("invalid input reached repository %d times", repo.calls)
	}
}

func TestNoteHTTPListBindsFiltersSortAndPageMetadata(t *testing.T) {
	for _, tt := range []struct {
		path, sortBy, sortOrder, keyword string
		page, size                       int
		completed                        *bool
	}{
		{path: "/api/notes", sortBy: "created_at", sortOrder: "desc", page: 1, size: 10},
		{path: "/api/notes?page=2&pageSize=3&sortBy=createdAt&sortOrder=ASC&completed=false&keyword=%20Term%20", sortBy: "created_at", sortOrder: "asc", keyword: "Term", page: 2, size: 3, completed: func() *bool { b := false; return &b }()},
		{path: "/api/notes?pageSize=999&sortBy=updatedAt&sortOrder=asc&completed=true", sortBy: "updated_at", sortOrder: "asc", page: 1, size: 100, completed: func() *bool { b := true; return &b }()},
	} {
		repo := &handlerNoteRepo{notes: make(map[int64]entity.Note)}
		result, _ := noteHTTPRequest(t, noteHTTPRouter(t, repo), 7, http.MethodGet, tt.path, "", http.StatusOK)
		p := repo.listParams
		if repo.listOwner != 7 || p.SortBy != tt.sortBy || p.SortOrder != tt.sortOrder || p.Keyword != tt.keyword || p.Page != tt.page || p.PageSize != tt.size || (p.Completed == nil) != (tt.completed == nil) {
			t.Fatalf("list binding/normalization wrong: %#v", p)
		}
		if p.Completed != nil && *p.Completed != *tt.completed {
			t.Fatal("false/true filter lost")
		}
		var page struct {
			Items             []entity.Note `json:"items"`
			Total, Page, Size int
		}
		if err := json.Unmarshal(result.Data, &page); err != nil {
			t.Fatal(err)
		}
		if page.Items == nil || len(page.Items) != 0 || page.Total != 0 || page.Page != tt.page || page.Size != tt.size {
			t.Fatalf("invalid empty page response: %s", result.Data)
		}
	}
}

func TestNoteHTTPDatabaseFailuresStayServerErrors(t *testing.T) {
	failure := errors.New("private SQL credentials")
	repo := &handlerNoteRepo{notes: make(map[int64]entity.Note), readErr: failure, writeErr: failure}
	router := noteHTTPRouter(t, repo)
	for _, tt := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/notes", `{"title":"valid"}`}, {http.MethodGet, "/api/notes", ""}, {http.MethodGet, "/api/notes/12", ""}, {http.MethodPatch, "/api/notes/12", `{"completed":false}`}, {http.MethodDelete, "/api/notes/12", ""},
	} {
		_, recorder := noteHTTPRequest(t, router, 7, tt.method, tt.path, tt.body, http.StatusInternalServerError)
		if strings.Contains(recorder.Body.String(), "private SQL credentials") {
			t.Fatal("internal database failure leaked")
		}
	}
}
