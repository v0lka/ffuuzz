//go:build darwin

package localdb

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func processBirth(pid int) (int64, bool, error) {
	if pid < 2 {
		return 0, false, ErrOrphan
	}
	// The scalar wrapper maps Darwin's zero-byte "no such PID" result to EIO.
	// The slice wrapper preserves that distinction from a failed identity query.
	entries, err := unix.SysctlKinfoProcSlice("kern.proc.pid", pid)
	if errors.Is(err, unix.ESRCH) || errors.Is(err, unix.ENOENT) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, ErrOrphan
	}
	if len(entries) == 0 {
		return 0, false, nil
	}
	if len(entries) != 1 {
		return 0, false, ErrOrphan
	}
	return birthFromInfo(&entries[0], pid)
}

func birthFromInfo(info *unix.KinfoProc, pid int) (int64, bool, error) {
	// Darwin sys/proc.h: SZOMB=5. A zombie cannot execute or hold a live
	// database; its credentials may already be gone. Clean shutdown is attested
	// separately from the cluster control file before ownership is released.
	if int(info.Proc.P_pid) != pid || info.Proc.P_stat == 5 {
		return 0, false, nil
	}
	if info.Eproc.Ucred.Uid != uint32(os.Geteuid()) {
		return 0, true, ErrOrphan
	}
	return info.Proc.P_starttime.Sec*1_000_000 + int64(info.Proc.P_starttime.Usec), true, nil
}
