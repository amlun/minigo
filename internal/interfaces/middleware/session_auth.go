package middleware

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"minigo/internal/application/service"
	apperrors "minigo/internal/domain/errors"
	"minigo/internal/infrastructure/auth"
	resp "minigo/internal/interfaces/response"

	"github.com/gin-gonic/gin"
)

const ContextSessionIDKey = "session_id"

type SessionValidator interface {
	ValidateSession(context.Context, string, int64) error
}

// SessionAuthMiddleware requires a SID and checks the backing session and user.
// Legacy stateless JWT routes can continue using AuthMiddleware instead.
func SessionAuthMiddleware(validator SessionValidator) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, ok := parseBearer(c.Request)
		if !ok {
			abortSessionAuthentication(c)
			return
		}
		claims, err := auth.ParseToken(token)
		if err != nil || strings.TrimSpace(claims.SessionID) == "" {
			abortSessionAuthentication(c)
			return
		}
		if validator == nil {
			resp.Error(c, http.StatusServiceUnavailable, "会话服务暂不可用")
			c.Abort()
			return
		}
		if err := validator.ValidateSession(c.Request.Context(), claims.SessionID, claims.UserID); err != nil {
			if appErr, ok := apperrors.AsAppError(err); ok && appErr.Type == apperrors.AuthError && !errors.Is(err, service.ErrSessionUnavailable) {
				abortSessionAuthentication(c)
			} else {
				resp.Error(c, http.StatusServiceUnavailable, "会话服务暂不可用")
				c.Abort()
			}
			return
		}
		c.Set(ContextUserIDKey, claims.UserID)
		c.Set(ContextUserRoleKey, claims.UserRole)
		c.Set(ContextSessionIDKey, claims.SessionID)
		c.Next()
	}
}

func parseBearer(request *http.Request) (string, bool) {
	values := request.Header.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}
	parts := strings.Fields(values[0])
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}
	return parts[1], true
}

func abortSessionAuthentication(c *gin.Context) {
	c.Header("WWW-Authenticate", "Bearer")
	resp.Error(c, http.StatusUnauthorized, "会话无效或已过期")
	c.Abort()
}

func GetSessionIDFromContext(c *gin.Context) string { return c.GetString(ContextSessionIDKey) }
