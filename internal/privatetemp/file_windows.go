package privatetemp

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

func New() (*os.File, error) {
	for range 10 {
		name := filepath.Join(os.TempDir(), "ffuuzz-private-"+rand.Text())
		p, err := syscall.UTF16PtrFromString(name)
		if err != nil {
			return nil, err
		}
		// CREATE_NEW is atomic. DELETE_ON_CLOSE gives the descriptor ownership
		// of cleanup on Windows, where unlinking a normal open file is blocked.
		const deleteOnClose = 0x04000000
		const temporary = 0x00000100
		const deleteAccess = 0x00010000
		h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE|deleteAccess, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.CREATE_NEW, temporary|deleteOnClose, 0)
		if errors.Is(err, syscall.ERROR_FILE_EXISTS) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return os.NewFile(uintptr(h), name), nil
	}
	return nil, errors.New("cannot allocate private temporary file")
}
