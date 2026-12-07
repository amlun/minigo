package handlers

import (
	"context"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"strconv"
	"time"

	filestore "minigo/internal/domain/storage"
	"minigo/internal/interfaces/middleware"
	resp "minigo/internal/interfaces/response"

	"github.com/gin-gonic/gin"
)

// FileHandler serves authenticated private files through the Store contract.
type FileHandler struct {
	store        filestore.Store
	maxFileBytes int64
}

func NewFileHandler(store filestore.Store, maxFileBytes int64) *FileHandler {
	if maxFileBytes <= 0 || maxFileBytes > math.MaxInt64-(1<<20) {
		maxFileBytes = filestore.DefaultMaxBytes
	}
	return &FileHandler{store: store, maxFileBytes: maxFileBytes}
}

// Upload accepts exactly one multipart part named file. No multipart temporary
// files are created; the request and object are bounded while streaming.
func (h *FileHandler) Upload(c *gin.Context) {
	ownerID := middleware.GetUserIDFromContext(c)
	if !requireAuthUserID(c, ownerID) {
		return
	}
	c.Header("Cache-Control", "no-store")
	if h.store == nil {
		fileError(c, errors.New("storage unavailable"))
		return
	}
	bodyLimit := h.maxFileBytes + 1<<20 // Room for bounded multipart framing.
	if c.Request.ContentLength > bodyLimit {
		fileError(c, filestore.ErrTooLarge)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, bodyLimit)
	reader, err := c.Request.MultipartReader()
	if err != nil {
		fileError(c, filestore.ErrInvalidFile)
		return
	}
	part, err := reader.NextPart()
	if err != nil {
		multipartReadError(c, err)
		return
	}
	defer part.Close()
	if part.FormName() != "file" || part.FileName() == "" {
		fileError(c, filestore.ErrInvalidFile)
		return
	}
	_, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	filename := params["filename"]
	if err != nil || filename != part.FileName() {
		fileError(c, filestore.ErrInvalidFile)
		return
	}
	limited := &io.LimitedReader{R: part, N: h.maxFileBytes + 1}
	object, err := h.store.Put(c.Request.Context(), ownerID, filename, limited)
	if err != nil {
		uploadReadError(c, err)
		return
	}
	if err = c.Request.Context().Err(); err != nil {
		h.cleanup(c, ownerID, object.Key)
		fileError(c, err)
		return
	}
	// A replacement Store must consume the whole source on success. Check this
	// independently so an early-returning backend cannot bypass the HTTP limit
	// or turn a truncated object into a successful upload.
	remaining, err := io.Copy(io.Discard, limited)
	if err != nil {
		h.cleanup(c, ownerID, object.Key)
		uploadReadError(c, err)
		return
	}
	if limited.N == 0 || object.Size > h.maxFileBytes {
		h.cleanup(c, ownerID, object.Key)
		fileError(c, filestore.ErrTooLarge)
		return
	}
	if remaining != 0 || object.Size <= 0 || object.Size != h.maxFileBytes+1-limited.N {
		h.cleanup(c, ownerID, object.Key)
		fileError(c, filestore.ErrInvalidFile)
		return
	}
	// A second part, truncated trailer, or overlong trailer invalidates the
	// entire upload. Delete the object using a live cleanup context.
	if _, err = reader.NextPart(); err != io.EOF {
		h.cleanup(c, ownerID, object.Key)
		multipartReadError(c, err)
		return
	}
	// MultipartReader stops at the final boundary, before the optional epilogue.
	// Drain the bounded body as well, including when Content-Length is unknown.
	if _, err = io.Copy(io.Discard, c.Request.Body); err != nil {
		h.cleanup(c, ownerID, object.Key)
		multipartReadError(c, err)
		return
	}
	if err = c.Request.Context().Err(); err != nil {
		h.cleanup(c, ownerID, object.Key)
		fileError(c, err)
		return
	}
	resp.Ok(c, object)
}

func (h *FileHandler) Download(c *gin.Context) {
	ownerID := middleware.GetUserIDFromContext(c)
	if !requireAuthUserID(c, ownerID) {
		return
	}
	c.Header("Cache-Control", "private, no-store")
	if h.store == nil {
		fileError(c, errors.New("storage unavailable"))
		return
	}
	object, reader, err := h.store.Open(c.Request.Context(), ownerID, c.Param("key"))
	if err != nil {
		fileError(c, err)
		return
	}
	defer reader.Close()
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": object.Name}))
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Type", object.ContentType)
	c.Header("Content-Length", strconv.FormatInt(object.Size, 10))
	c.Status(http.StatusOK)
	_, _ = io.Copy(c.Writer, reader)
}

func (h *FileHandler) Delete(c *gin.Context) {
	ownerID := middleware.GetUserIDFromContext(c)
	if !requireAuthUserID(c, ownerID) {
		return
	}
	c.Header("Cache-Control", "no-store")
	if h.store == nil {
		fileError(c, errors.New("storage unavailable"))
		return
	}
	if err := h.store.Delete(c.Request.Context(), ownerID, c.Param("key")); err != nil {
		fileError(c, err)
		return
	}
	resp.Ok(c, nil)
}

func (h *FileHandler) cleanup(c *gin.Context, ownerID int64, key string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 2*time.Second)
	defer cancel()
	_ = h.store.Delete(ctx, ownerID, key)
}

func multipartReadError(c *gin.Context, err error) {
	var bodyError *http.MaxBytesError
	if !errors.As(err, &bodyError) {
		// Framing and MIME header errors are malformed client input, including
		// errors that do not wrap io.EOF (for example an invalid second header).
		err = filestore.ErrInvalidFile
	}
	uploadReadError(c, err)
}

func uploadReadError(c *gin.Context, err error) {
	var bodyError *http.MaxBytesError
	if errors.As(err, &bodyError) {
		err = filestore.ErrTooLarge
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = filestore.ErrInvalidFile
	}
	fileError(c, err)
}

func fileError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, filestore.ErrTooLarge):
		resp.ErrorWithStatus(c, http.StatusRequestEntityTooLarge, "FILE_TOO_LARGE", "文件或请求体超过大小限制")
	case errors.Is(err, filestore.ErrUnsupportedType):
		resp.ErrorWithStatus(c, http.StatusUnsupportedMediaType, "FILE_TYPE_UNSUPPORTED", "不支持的文件类型")
	case errors.Is(err, filestore.ErrNotFound), errors.Is(err, filestore.ErrUnsafePath):
		resp.ErrorWithStatus(c, http.StatusNotFound, "FILE_NOT_FOUND", "文件不存在")
	case errors.Is(err, filestore.ErrInvalidFile):
		resp.ErrorWithStatus(c, http.StatusBadRequest, "FILE_INVALID", "请上传一个有效文件")
	default:
		resp.ErrorWithStatus(c, http.StatusInternalServerError, "FILE_STORAGE_ERROR", "文件操作失败")
	}
	c.Abort()
}
