//go:build darwin || linux || freebsd || openbsd || netbsd || dragonfly

package storage

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	filestore "minigo/internal/domain/storage"

	"golang.org/x/sys/unix"
)

type safeDirectory struct{ fd int }

func openStorageRoot(path string) (*safeDirectory, error) {
	if strings.TrimSpace(path) == "" {
		return nil, filestore.ErrUnsafePath
	}
	absolute, err := filepath.Abs(path)
	if err != nil || absolute == string(filepath.Separator) {
		return nil, filestore.ErrUnsafePath
	}
	fd, err := unix.Open(string(filepath.Separator), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	for _, segment := range strings.Split(strings.TrimPrefix(absolute, string(filepath.Separator)), string(filepath.Separator)) {
		next, openErr := unix.Openat(fd, segment, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if errors.Is(openErr, unix.ENOENT) {
			if mkdirErr := unix.Mkdirat(fd, segment, 0700); mkdirErr != nil && !errors.Is(mkdirErr, unix.EEXIST) {
				_ = unix.Close(fd)
				return nil, mkdirErr
			}
			next, openErr = unix.Openat(fd, segment, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		}
		_ = unix.Close(fd)
		if openErr != nil {
			return nil, safePathError(openErr)
		}
		fd = next
	}
	if err := unix.Fchmod(fd, 0700); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return &safeDirectory{fd}, nil
}

func (d *safeDirectory) owner(ownerID int64, create bool) (*safeDirectory, error) {
	name := strconv.FormatInt(ownerID, 10)
	if create {
		if err := unix.Mkdirat(d.fd, name, 0700); err != nil && !errors.Is(err, unix.EEXIST) {
			return nil, safePathError(err)
		}
	}
	fd, err := unix.Openat(d.fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, safePathError(err)
	}
	if err := unix.Fchmod(fd, 0700); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return &safeDirectory{fd}, nil
}

func (d *safeDirectory) create(name string) (*os.File, error) {
	fd, err := unix.Openat(d.fd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, safePathError(err)
	}
	return os.NewFile(uintptr(fd), name), nil
}

func (d *safeDirectory) open(name string) (*os.File, error) {
	fd, err := unix.Openat(d.fd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, safePathError(err)
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 {
		_ = unix.Close(fd)
		return nil, filestore.ErrUnsafePath
	}
	return os.NewFile(uintptr(fd), name), nil
}

func (d *safeDirectory) publish(temporary, key string) error {
	// Linkat fails if the final name exists, unlike Renameat's overwrite semantics.
	if err := unix.Linkat(d.fd, temporary, d.fd, key, 0); err != nil {
		return safePathError(err)
	}
	if err := unix.Unlinkat(d.fd, temporary, 0); err != nil {
		_ = unix.Unlinkat(d.fd, key, 0)
		return err
	}
	return nil
}

func (d *safeDirectory) remove(name string) error { return safePathError(unix.Unlinkat(d.fd, name, 0)) }
func (d *safeDirectory) close() error             { return unix.Close(d.fd) }

func safePathError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, unix.ENOENT):
		return filestore.ErrNotFound
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOTDIR):
		return filestore.ErrUnsafePath
	default:
		return err
	}
}
