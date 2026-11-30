package localdb

import (
	"errors"
	"syscall"
)

func filesystemError(err error) error {
	if errors.Is(err, syscall.ENOSPC) {
		return ErrDiskFull
	}
	return ErrPermission
}
