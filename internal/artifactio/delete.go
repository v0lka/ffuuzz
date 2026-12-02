package artifactio

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

// DeletionRoot binds queued cleanup to the original configured directory.
func DeletionRoot(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", errors.New("artifact root unavailable")
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", errors.New("artifact root unavailable")
	}
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() || len(real) > 4096 {
		return "", errors.New("artifact root unavailable")
	}
	return real, nil
}

// RemoveEvidence unlinks only canonical evidence names through confined handles.
// Missing files are successful retries; directory sync precedes receipt removal.
func RemoveEvidence(ctx context.Context, dir, campaign, finding string) error {
	for _, id := range []string{campaign, finding} {
		parsed, err := uuid.Parse(id)
		if err != nil || parsed.String() != id {
			return errors.New("invalid evidence identity")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return errors.New("artifact root unavailable")
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(campaign)
	if os.IsNotExist(err) {
		return syncPublicationDirectory(root, ".")
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid evidence directory")
	}
	parent, err := root.OpenRoot(campaign)
	if err != nil {
		return errors.New("evidence directory unavailable")
	}
	defer func() { _ = parent.Close() }()
	opened, err := parent.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return errors.New("evidence directory changed")
	}
	// Leaf symlinks are unlinked themselves, never followed. Remove also checks
	// the old fixed staging name; random staging files have startup cleanup.
	for _, name := range []string{finding + ".json", finding + ".json.tmp"} {
		if err := ctx.Err(); err != nil {
			return err
		}
		leaf, err := parent.Lstat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || leaf.IsDir() {
			return errors.New("invalid evidence file")
		}
		if err := parent.Remove(name); err != nil && !os.IsNotExist(err) {
			return errors.New("evidence removal failed")
		}
	}
	return syncPublicationDirectory(parent, ".")
}
