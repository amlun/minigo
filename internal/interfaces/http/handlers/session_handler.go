package handlers

import (
	"context"
	"errors"
	"net/http"

	"minigo/internal/application/service"
	apperrors "minigo/internal/domain/errors"
	"minigo/internal/interfaces/dto"
	"minigo/internal/interfaces/middleware"
	resp "minigo/internal/interfaces/response"

	"github.com/gin-gonic/gin"
)

type SessionOperations interface {
	Login(context.Context, string, string) (service.SessionTokens, error)
	Refresh(context.Context, string) (service.SessionTokens, error)
	Logout(context.Context, string) error
}

type SessionHandler struct{ service SessionOperations }

func NewSessionHandler(svc SessionOperations) *SessionHandler { return &SessionHandler{service: svc} }

func (h *SessionHandler) Login(c *gin.Context) {
	sessionNoStore(c)
	var req dto.ShopLoginRequest
	if !middleware.ValidateAndBindJSON(c, &req) {
		return
	}
	if !h.available(c) {
		return
	}
	tokens, err := h.service.Login(c.Request.Context(), req.Phone, req.Password)
	if err != nil {
		sessionHandlerError(c, err)
		return
	}
	resp.Ok(c, tokens)
}

func (h *SessionHandler) Refresh(c *gin.Context) {
	sessionNoStore(c)
	var req struct {
		RefreshToken string `json:"refresh_token" binding:"required"`
	}
	if !middleware.ValidateAndBindJSON(c, &req) {
		return
	}
	if !h.available(c) {
		return
	}
	tokens, err := h.service.Refresh(c.Request.Context(), req.RefreshToken)
	if err != nil {
		sessionHandlerError(c, err)
		return
	}
	resp.Ok(c, tokens)
}

// Logout must be registered behind SessionAuthMiddleware; the SID never comes
// from a client-supplied logout body or query parameter.
func (h *SessionHandler) Logout(c *gin.Context) {
	sessionNoStore(c)
	id := middleware.GetSessionIDFromContext(c)
	if id == "" || middleware.GetUserIDFromContext(c) <= 0 {
		c.Header("WWW-Authenticate", "Bearer")
		resp.Error(c, http.StatusUnauthorized, "未认证的请求")
		return
	}
	if !h.available(c) {
		return
	}
	if err := h.service.Logout(c.Request.Context(), id); err != nil {
		sessionHandlerError(c, err)
		return
	}
	resp.Ok(c, nil)
}

func (h *SessionHandler) available(c *gin.Context) bool {
	if h.service == nil {
		resp.Error(c, http.StatusServiceUnavailable, "会话服务暂不可用")
		return false
	}
	return true
}

func sessionNoStore(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
}

func sessionHandlerError(c *gin.Context, err error) {
	if errors.Is(err, service.ErrSessionUnavailable) {
		resp.Error(c, http.StatusServiceUnavailable, "会话服务暂不可用")
		return
	}
	if appErr, ok := apperrors.AsAppError(err); ok && appErr.Type == apperrors.AuthError {
		c.Header("WWW-Authenticate", "Bearer")
	}
	middleware.HandleError(c, err)
}
