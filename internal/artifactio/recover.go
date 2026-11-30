package artifactio

import (
	"context"
	"errors"
	"os"
)

// SyncRecovered confirms an interrupted publication before its receipt becomes
// READY. A visible rename after a process restart does not prove that the
// previous publisher completed directory sync before it was interrupted.
// No file is replaced and no extra staging capacity is needed at a full quota.
func SyncRecovered(ctx context.Context, dir, relative string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	campaign, err := publicationDirectory(relative, nil)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	directory, err := root.Lstat(campaign)
	if err != nil || !directory.IsDir() || directory.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid artifact directory")
	}
	info, err := root.Lstat(relative)
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxBytes {
		return errors.New("unsupported artifact file")
	}
	f, err := root.OpenFile(relative, os.O_RDONLY|nonblock, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return errors.New("artifact changed during recovery")
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := syncPublicationDirectory(root, campaign); err != nil {
		return err
	}
	if err := syncPublicationDirectory(root, "."); err != nil {
		return err
	}
	return ctx.Err()
}
