//go:build !darwin && !linux

package localdb

import (
	"os"
	"syscall"
)

func ownedByAccount(os.FileInfo) bool                                { return false }
func lockProfile(string) (*os.File, error)                           { return nil, ErrUnsupported }
func unlockProfile(*os.File) error                                   { return ErrUnsupported }
func processGroup(command *syscall.SysProcAttr) *syscall.SysProcAttr { return command }
func stopInitialization(int) error                                   { return ErrUnsupported }
