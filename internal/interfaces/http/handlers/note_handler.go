package handlers

import (
	"errors"
	"net/http"

	appsvc "minigo/internal/application/service"
	apperrors "minigo/internal/domain/errors"
	"minigo/internal/interfaces/dto"
	"minigo/internal/interfaces/middleware"
	"minigo/internal/interfaces/response"

	"github.com/gin-gonic/gin"
)

// NoteHandler exposes only the authenticated owner's resources.
type NoteHandler struct{ service *appsvc.NoteService }

func NewNoteHandler(service *appsvc.NoteService) *NoteHandler { return &NoteHandler{service: service} }

// Register permits a derived app to supply session authentication or its own
// identity middleware. The default uses the template's stateless JWT middleware.
func (h *NoteHandler) Register(api *gin.RouterGroup, authentication ...gin.HandlerFunc) {
	if len(authentication) == 0 {
		authentication = []gin.HandlerFunc{middleware.AuthMiddleware()}
	}
	group := api.Group("/notes", authentication...)
	group.GET("", h.List)
	group.POST("", h.Create)
	group.GET("/:id", h.Get)
	group.PATCH("/:id", h.Update)
	group.DELETE("/:id", h.Delete)
}

func noteOwner(c *gin.Context) (int64, bool) {
	c.Header("Cache-Control", "private, no-store")
	owner := middleware.GetUserIDFromContext(c)
	return owner, requireAuthUserID(c, owner)
}

func (h *NoteHandler) Create(c *gin.Context) {
	owner, ok := noteOwner(c)
	if !ok {
		return
	}
	var req dto.NoteCreateRequest
	if !middleware.ValidateAndBindJSON(c, &req) {
		return
	}
	note, err := h.service.Create(c.Request.Context(), owner, appsvc.CreateNoteParams{Title: req.Title, Content: req.Content, Completed: req.Completed})
	if err != nil {
		noteError(c, err)
		return
	}
	response.Ok(c, note)
}
func (h *NoteHandler) List(c *gin.Context) {
	owner, ok := noteOwner(c)
	if !ok {
		return
	}
	var req dto.NoteListRequest
	if !middleware.ValidateAndBindQuery(c, &req) {
		return
	}
	params := req.Params()
	notes, total, err := h.service.List(c.Request.Context(), owner, params)
	if err != nil {
		noteError(c, err)
		return
	}
	response.OkWithPage(c, notes, total, params.Page, params.PageSize)
}
func (h *NoteHandler) Get(c *gin.Context) {
	owner, ok := noteOwner(c)
	if !ok {
		return
	}
	id, ok := middleware.ValidateIDParam(c, "id")
	if !ok {
		return
	}
	note, err := h.service.Get(c.Request.Context(), owner, id)
	if err != nil {
		noteError(c, err)
		return
	}
	response.Ok(c, note)
}
func (h *NoteHandler) Update(c *gin.Context) {
	owner, ok := noteOwner(c)
	if !ok {
		return
	}
	id, ok := middleware.ValidateIDParam(c, "id")
	if !ok {
		return
	}
	var req dto.NoteUpdateRequest
	if !middleware.ValidateAndBindJSON(c, &req) {
		return
	}
	note, err := h.service.Update(c.Request.Context(), owner, id, appsvc.UpdateNoteParams{Title: req.Title, Content: req.Content, Completed: req.Completed})
	if err != nil {
		noteError(c, err)
		return
	}
	response.Ok(c, note)
}
func (h *NoteHandler) Delete(c *gin.Context) {
	owner, ok := noteOwner(c)
	if !ok {
		return
	}
	id, ok := middleware.ValidateIDParam(c, "id")
	if !ok {
		return
	}
	if err := h.service.Delete(c.Request.Context(), owner, id); err != nil {
		noteError(c, err)
		return
	}
	response.Ok(c, nil)
}
func noteError(c *gin.Context, err error) {
	if errors.Is(err, apperrors.ErrDuplicateResource) {
		response.ErrorWithStatus(c, http.StatusConflict, "NOTE_TITLE_EXISTS", "已存在同标题的笔记")
	} else {
		response.HandleError(c, err)
	}
}
