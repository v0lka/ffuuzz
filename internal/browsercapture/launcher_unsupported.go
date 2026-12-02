//go:build !darwin || !arm64

package browsercapture

import (
	"context"
	"os"

	"ffuuzz/internal/browserinstall"
)

func newPlatformChromeLauncher() Launcher {
	return &chromeLauncher{discover: func(context.Context) (browserinstall.Installation, error) {
		return browserinstall.Installation{}, browserinstall.ErrUnsupported
	}}
}
func profileOwnedByCurrentUser(os.FileInfo) bool { return false }
