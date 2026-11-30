//go:build darwin || linux

package localdb

import (
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

func ownedByAccount(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

func lockProfile(profile string) (*os.File, error) {
	path := filepath.Join(profile, ".profile.lock")
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, ErrPermission
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || !ownedByAccount(info) {
		_ = f.Close()
		return nil, ErrPermission
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, ErrBusy
	}
	return f, nil
}

func unlockProfile(f *os.File) error {
	if err := unix.Flock(int(f.Fd()), unix.LOCK_UN); err != nil {
		return ErrPermission
	}
	if err := f.Close(); err != nil {
		return ErrPermission
	}
	return nil
}

func processGroup(command *syscall.SysProcAttr) *syscall.SysProcAttr {
	if command == nil {
		command = &syscall.SysProcAttr{}
	}
	command.Setpgid = true
	return command
}

func stopInitialization(pid int) error { return unix.Kill(-pid, unix.SIGTERM) }
