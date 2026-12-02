//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris && !windows

package store

import (
	"errors"
	"os"
)

const certFileOpenFlags = 0

func tryCertLock(_ *os.File) (bool, error) {
	return false, errors.New("disk certificate storage requires OS file locking on this platform; use memory_only")
}
