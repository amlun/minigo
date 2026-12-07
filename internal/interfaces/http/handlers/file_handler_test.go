//go:build darwin || linux || freebsd || openbsd || netbsd || dragonfly

package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	filestore "minigo/internal/domain/storage"
	localstorage "minigo/internal/infrastructure/storage"
	"minigo/internal/interfaces/middleware"

	"github.com/gin-gonic/gin"
)

func fileTestStore(t *testing.T, limit int64) (*localstorage.Local, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := localstorage.NewLocal(root, limit, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, root
}

func fileTestRouter(store filestore.Store, limit, ownerID int64) *gin.Engine {
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set(middleware.ContextUserIDKey, ownerID) })
	handler := NewFileHandler(store, limit)
	router.POST("/files", handler.Upload)
	router.GET("/files/:key", handler.Download)
	router.DELETE("/files/:key", handler.Delete)
	return router
}

func fileMultipart(t *testing.T, field, filename string, content []byte, extra bool) ([]byte, string, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": field, "filename": filename}))
	// Deliberately untrusted: detection must use the bytes, not this header.
	header.Set("Content-Type", "application/octet-stream")
	part, err := writer.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatal(err)
	}
	if extra {
		if err := writer.WriteField("extra", "value"); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes(), writer.FormDataContentType(), writer.Boundary()
}

func serveFileUpload(router *gin.Engine, body []byte, contentType string, unknownLength bool) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/files", bytes.NewReader(body))
	request.Header.Set("Content-Type", contentType)
	if unknownLength {
		request.ContentLength = -1
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func TestFileHandlerCompleteLifecycleAndOwnerIsolation(t *testing.T) {
	store, root := fileTestStore(t, 2048)
	owner := fileTestRouter(store, 2048, 41)
	other := fileTestRouter(store, 2048, 42)
	content := bytes.Repeat([]byte("private text\n"), 60)
	body, contentType, _ := fileMultipart(t, "file", "报告.txt", content, false)
	upload := serveFileUpload(owner, body, contentType, true)
	var result struct {
		Success bool             `json:"success"`
		Data    filestore.Object `json:"data"`
	}
	if err := json.Unmarshal(upload.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	object := result.Data
	if upload.Code != http.StatusOK || !result.Success || !localstorage.ValidKey(object.Key) || object.Name != "报告.txt" || object.Size != int64(len(content)) || object.ContentType != "text/plain; charset=utf-8" {
		t.Fatalf("upload: status=%d body=%s", upload.Code, upload.Body.String())
	}
	if upload.Header().Get("Cache-Control") != "no-store" || strings.Contains(upload.Body.String(), root) {
		t.Fatal("upload leaked a filesystem path or allowed shared caching")
	}
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		response := httptest.NewRecorder()
		other.ServeHTTP(response, httptest.NewRequest(method, "/files/"+object.Key, nil))
		if response.Code != http.StatusNotFound {
			t.Fatalf("other owner %s: status=%d body=%s", method, response.Code, response.Body.String())
		}
	}
	download := httptest.NewRecorder()
	owner.ServeHTTP(download, httptest.NewRequest(http.MethodGet, "/files/"+object.Key, nil))
	if download.Code != http.StatusOK || !bytes.Equal(download.Body.Bytes(), content) {
		t.Fatalf("download: status=%d body=%s", download.Code, download.Body.String())
	}
	if download.Header().Get("Cache-Control") != "private, no-store" || download.Header().Get("X-Content-Type-Options") != "nosniff" || download.Header().Get("Content-Type") != object.ContentType || download.Header().Get("Content-Length") != strconv.Itoa(len(content)) {
		t.Fatalf("download headers: %v", download.Header())
	}
	disposition, params, err := mime.ParseMediaType(download.Header().Get("Content-Disposition"))
	if err != nil || disposition != "attachment" || params["filename"] != object.Name {
		t.Fatalf("attachment disposition: %s %v %v", disposition, params, err)
	}
	deleted := httptest.NewRecorder()
	owner.ServeHTTP(deleted, httptest.NewRequest(http.MethodDelete, "/files/"+object.Key, nil))
	if deleted.Code != http.StatusOK || deleted.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("delete: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	missing := httptest.NewRecorder()
	owner.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, "/files/"+object.Key, nil))
	if missing.Code != http.StatusNotFound {
		t.Fatalf("deleted object readable: status=%d", missing.Code)
	}
	entries, err := os.ReadDir(filepath.Join(root, "41"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("delete left files behind: %v %v", entries, err)
	}
}

func TestFileHandlerRejectsMalformedOversizedAndUnsupportedUploads(t *testing.T) {
	valid, contentType, boundary := fileMultipart(t, "file", "file.txt", []byte("content"), false)
	wrongField, wrongFieldType, _ := fileMultipart(t, "other", "file.txt", []byte("content"), false)
	traversal, traversalType, _ := fileMultipart(t, "file", "../escape.txt", []byte("content"), false)
	backslash, backslashType, _ := fileMultipart(t, "file", `..\escape.txt`, []byte("content"), false)
	empty, emptyType, _ := fileMultipart(t, "file", "empty.txt", nil, false)
	oversized, oversizedType, _ := fileMultipart(t, "file", "file.txt", bytes.Repeat([]byte("a"), 33), false)
	unsupported, unsupportedType, _ := fileMultipart(t, "file", "file.txt", []byte("<html>"), false)
	extra, extraType, _ := fileMultipart(t, "file", "file.txt", []byte("content"), true)
	malformedSecond := []byte(strings.TrimSuffix(string(valid), "\r\n--"+boundary+"--\r\n") + "\r\n--" + boundary + "\r\nbroken-header\r\n\r\nvalue\r\n--" + boundary + "--\r\n")
	trailing := append(bytes.Clone(valid), bytes.Repeat([]byte("x"), (1<<20)+1)...)
	for _, test := range []struct {
		name        string
		body        []byte
		contentType string
		status      int
		unknown     bool
	}{
		{"missing media type", valid, "", http.StatusBadRequest, false},
		{"not multipart", []byte("content"), "text/plain", http.StatusBadRequest, false},
		{"empty multipart", []byte("--" + boundary + "--\r\n"), contentType, http.StatusBadRequest, false},
		{"wrong field", wrongField, wrongFieldType, http.StatusBadRequest, false},
		{"traversal filename", traversal, traversalType, http.StatusBadRequest, false},
		{"backslash filename", backslash, backslashType, http.StatusBadRequest, false},
		{"empty file", empty, emptyType, http.StatusBadRequest, false},
		{"file size plus one", oversized, oversizedType, http.StatusRequestEntityTooLarge, true},
		{"sniff unsupported content", unsupported, unsupportedType, http.StatusUnsupportedMediaType, false},
		{"second part", extra, extraType, http.StatusBadRequest, false},
		{"truncated boundary", valid[:len(valid)-8], contentType, http.StatusBadRequest, true},
		{"malformed second header", malformedSecond, contentType, http.StatusBadRequest, true},
		{"known body size", trailing, contentType, http.StatusRequestEntityTooLarge, false},
		{"unknown body epilogue size", trailing, contentType, http.StatusRequestEntityTooLarge, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			// The backend has a larger limit to verify the HTTP boundary itself.
			store, root := fileTestStore(t, 128)
			response := serveFileUpload(fileTestRouter(store, 32, 1), test.body, test.contentType, test.unknown)
			if response.Code != test.status {
				t.Fatalf("status=%d want=%d body=%s", response.Code, test.status, response.Body.String())
			}
			entries, err := os.ReadDir(filepath.Join(root, "1"))
			if err != nil && !errors.Is(err, os.ErrNotExist) || len(entries) != 0 {
				t.Fatalf("failed upload retained objects: %v %v", entries, err)
			}
		})
	}
}

type fileStubStore struct {
	put    func(context.Context, int64, string, io.Reader) (filestore.Object, error)
	open   func(context.Context, int64, string) (filestore.Object, io.ReadCloser, error)
	delete func(context.Context, int64, string) error
}

func (s fileStubStore) Put(ctx context.Context, ownerID int64, name string, src io.Reader) (filestore.Object, error) {
	return s.put(ctx, ownerID, name, src)
}
func (s fileStubStore) Open(ctx context.Context, ownerID int64, key string) (filestore.Object, io.ReadCloser, error) {
	return s.open(ctx, ownerID, key)
}
func (s fileStubStore) Delete(ctx context.Context, ownerID int64, key string) error {
	return s.delete(ctx, ownerID, key)
}

func TestFileHandlerValidatesReplacementStoreAndCleanupContext(t *testing.T) {
	for _, test := range []string{"early return", "wrong size", "canceled request"} {
		t.Run(test, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			deleted := false
			key := strings.Repeat("a", 32)
			store := fileStubStore{
				put: func(_ context.Context, ownerID int64, name string, src io.Reader) (filestore.Object, error) {
					var size int64
					var err error
					if test == "early return" {
						size, err = io.CopyN(io.Discard, src, 1)
					} else {
						size, err = io.Copy(io.Discard, src)
					}
					if err != nil {
						return filestore.Object{}, err
					}
					if test == "wrong size" {
						size++
					}
					if test == "canceled request" {
						cancel()
					}
					return filestore.Object{Key: key, Name: name, Size: size}, nil
				},
				delete: func(cleanupCtx context.Context, ownerID int64, gotKey string) error {
					deleted = true
					deadline, bounded := cleanupCtx.Deadline()
					if cleanupCtx.Err() != nil || !bounded || time.Until(deadline) > 2*time.Second || ownerID != 7 || gotKey != key {
						t.Errorf("invalid cleanup context/namespace: %v %v %d %s", cleanupCtx.Err(), deadline, ownerID, gotKey)
					}
					return nil
				},
			}
			body, contentType, _ := fileMultipart(t, "file", "file.txt", []byte("content"), false)
			request := httptest.NewRequest(http.MethodPost, "/files", bytes.NewReader(body)).WithContext(ctx)
			request.Header.Set("Content-Type", contentType)
			response := httptest.NewRecorder()
			fileTestRouter(store, 32, 7).ServeHTTP(response, request)
			if response.Code < 400 || !deleted {
				t.Fatalf("invalid backend result succeeded or was retained: status=%d deleted=%v body=%s", response.Code, deleted, response.Body.String())
			}
		})
	}
}

func TestFileHandlerRequiresAuthenticationAndHidesBackendErrors(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		path := "/files"
		if method != http.MethodPost {
			path += "/" + strings.Repeat("a", 32)
		}
		response := httptest.NewRecorder()
		fileTestRouter(nil, 32, 0).ServeHTTP(response, httptest.NewRequest(method, path, nil))
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s: status=%d body=%s", method, response.Code, response.Body.String())
		}
	}
	for _, test := range []struct {
		err    error
		status int
	}{
		{filestore.ErrNotFound, http.StatusNotFound},
		{filestore.ErrUnsafePath, http.StatusNotFound},
		{filestore.ErrInvalidFile, http.StatusBadRequest},
		{errors.New("secret backend path /private/storage"), http.StatusInternalServerError},
	} {
		store := fileStubStore{open: func(context.Context, int64, string) (filestore.Object, io.ReadCloser, error) {
			return filestore.Object{}, nil, test.err
		}}
		response := httptest.NewRecorder()
		fileTestRouter(store, 32, 1).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/files/"+strings.Repeat("a", 32), nil))
		if response.Code != test.status || strings.Contains(response.Body.String(), "/private/storage") {
			t.Fatalf("unsafe error response: status=%d body=%s", response.Code, response.Body.String())
		}
	}
}
