//go:build !darwin && !linux

package localmodel

import "os"

func openReadOnly(path string) (*os.File, error) { return os.Open(path) }

// Managed preparation requires the reviewed Unix file-opening guarantees.
func openPartialFile(string, int64) (*os.File, error) { return nil, ErrUnsupported }
