//go:build !darwin

package localdb

func processBirth(int) (int64, bool, error) { return 0, false, ErrUnsupported }
