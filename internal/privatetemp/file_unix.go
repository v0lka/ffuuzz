//go:build !windows

package privatetemp

import "os"

func New() (*os.File, error) {
	f, err := os.CreateTemp("", "ffuuzz-private-*")
	if err != nil {
		return nil, err
	}
	// Unlink before any HTTP/credential data is written. The private descriptor
	// remains readable; closing it or process exit reclaims the anonymous file.
	if err := os.Remove(f.Name()); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
