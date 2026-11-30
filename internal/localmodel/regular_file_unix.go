//go:build darwin || linux

package localmodel

import (
	"os"
	"syscall"
)

func openReadOnly(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

// Resume only a single regular file; links must never redirect download writes.
func openPartialFile(path string, maxBytes int64) (*os.File, error) {
	before, err := os.Lstat(path)
	flags := os.O_RDWR | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	if os.IsNotExist(err) {
		flags |= os.O_CREATE | os.O_EXCL
	} else if err != nil {
		return nil, err
	} else if !before.Mode().IsRegular() || before.Size() < 0 || before.Size() > maxBytes {
		return nil, ErrIntegrity
	}
	f, err := os.OpenFile(path, flags, 0600)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil || !after.Mode().IsRegular() || after.Size() < 0 || after.Size() > maxBytes || before != nil && !os.SameFile(before, after) {
		_ = f.Close()
		return nil, ErrIntegrity
	}
	stat, ok := after.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		_ = f.Close()
		return nil, ErrIntegrity
	}
	return f, nil
}
