package response

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestUnknownErrorsDoNotExposeDetails(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	HandleError(c, errors.New("postgres://user:private-password@database:5432/app"))
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "private-password") || strings.Contains(w.Body.String(), "postgres://") {
		t.Fatalf("unsafe response: %d %s", w.Code, w.Body.String())
	}
}
