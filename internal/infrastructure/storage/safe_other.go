//go:build !darwin && !linux && !freebsd && !openbsd && !netbsd && !dragonfly

package storage

import (
	"errors"
	"os"
)

// Fail closed where no descriptor-relative, no-follow implementation is supplied.
// Another Store implementation can be used on these platforms.
type safeDirectory struct{}

var errUnsupportedPlatform = errors.New("local storage requires a supported Unix platform")

func openStorageRoot(string) (*safeDirectory, error)             { return nil, errUnsupportedPlatform }
func (*safeDirectory) owner(int64, bool) (*safeDirectory, error) { return nil, errUnsupportedPlatform }
func (*safeDirectory) create(string) (*os.File, error)           { return nil, errUnsupportedPlatform }
func (*safeDirectory) open(string) (*os.File, error)             { return nil, errUnsupportedPlatform }
func (*safeDirectory) publish(string, string) error              { return errUnsupportedPlatform }
func (*safeDirectory) remove(string) error                       { return errUnsupportedPlatform }
func (*safeDirectory) close() error                              { return nil }
