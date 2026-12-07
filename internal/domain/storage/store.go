// Package storage defines the small contract shared by file handlers and backends.
package storage

import (
	"context"
	"errors"
	"io"
)

const DefaultMaxBytes int64 = 8 << 20

var (
	ErrInvalidFile     = errors.New("invalid file")
	ErrTooLarge        = errors.New("file exceeds size limit")
	ErrUnsupportedType = errors.New("unsupported file type")
	ErrNotFound        = errors.New("file not found")
	ErrUnsafePath      = errors.New("unsafe storage path")
)

// Object exposes an opaque key, never a filesystem path or another owner's ID.
type Object struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	ContentType string `json:"contentType"`
	Size        int64  `json:"size"`
}

// Store enforces the owner namespace in every operation. A successful Put must
// consume src through EOF and report the actual content size; implementations must
// bound and validate that content and clean up an incomplete Put. Open returns a
// reader positioned at the file content. Callers must Close that reader.
type Store interface {
	Put(ctx context.Context, ownerID int64, filename string, src io.Reader) (Object, error)
	Open(ctx context.Context, ownerID int64, key string) (Object, io.ReadCloser, error)
	Delete(ctx context.Context, ownerID int64, key string) error
}
