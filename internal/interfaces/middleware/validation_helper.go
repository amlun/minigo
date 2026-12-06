package middleware

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"minigo/internal/infrastructure/logging"
	"minigo/internal/interfaces/response"
)

func abortValidation(c *gin.Context, code, message string) {
	response.ErrorWithStatus(c, http.StatusBadRequest, code, message)
	c.Abort()
}

// ValidateAndBindJSON validates a JSON body and preserves a body-limit error as 413.
func ValidateAndBindJSON(c *gin.Context, req interface{}) bool {
	if err := c.ShouldBindJSON(req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			response.Error(c, http.StatusRequestEntityTooLarge, "请求体过大")
			c.Abort()
			return false
		}
		logging.L().WithField("request_id", GetRequestID(c)).Debug("invalid_json_parameters")
		abortValidation(c, "BIND_JSON_ERROR", "参数错误，请检查 JSON 格式及必填字段")
		return false
	}
	return true
}

func ValidateAndBindQuery(c *gin.Context, req interface{}) bool {
	if err := c.ShouldBindQuery(req); err != nil {
		abortValidation(c, "BIND_QUERY_ERROR", "查询参数错误")
		return false
	}
	return true
}

func ValidateAndBindURI(c *gin.Context, req interface{}) bool {
	if err := c.ShouldBindUri(req); err != nil {
		abortValidation(c, "BIND_URI_ERROR", "路径参数错误")
		return false
	}
	return true
}

func ValidateIDParam(c *gin.Context, paramName string) (int64, bool) {
	id, err := strconv.ParseInt(c.Param(paramName), 10, 64)
	if err != nil || id <= 0 {
		abortValidation(c, "INVALID_ID_ERROR", "无效的ID参数")
		return 0, false
	}
	return id, true
}

func ValidatePagination(page, size *int) {
	if *page <= 0 {
		*page = 1
	}
	if *size <= 0 {
		*size = 10
	}
	if *size > 100 {
		*size = 100
	}
}

func ValidateRequiredString(c *gin.Context, value, fieldName string) bool {
	if value == "" {
		abortValidation(c, "MISSING_REQUIRED_ERROR", fieldName+"不能为空")
		return false
	}
	return true
}

func ValidatePositiveInt64(c *gin.Context, value int64, fieldName string) bool {
	if value <= 0 {
		abortValidation(c, "INVALID_POSITIVE_ERROR", fieldName+"必须大于0")
		return false
	}
	return true
}
