package artifactio

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// Budget serializes publication in the owning runtime. Existing evidence counts
// towards the cap, and temporary replacement bytes count until rename finishes.
type Budget struct {
	mu       sync.Mutex
	dir      string
	maxBytes int64
	maxFiles int
	bytes    int64
	files    int
	// Optional per-instance seam for durability failure tests; nil uses fsync.
	syncDirectory func(*os.Root, string) error
}

func NewBudget(dir string, maxBytes int64, maxFiles int) (*Budget, error) {
	return NewBudgetContext(context.Background(), dir, maxBytes, maxFiles)
}

// Startup scans share cancellation with the runtime that owns the directory.
func NewBudgetContext(ctx context.Context, dir string, maxBytes int64, maxFiles int) (*Budget, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxBytes < 1 || maxFiles < 1 {
		return nil, errors.New("positive artifact budgets required")
	}
	b := &Budget{dir: dir, maxBytes: maxBytes, maxFiles: maxFiles}
	if err := b.scan(ctx); err != nil {
		return nil, err
	}
	return b, nil
}
func (b *Budget) scan(ctx context.Context) error {
	var bytes int64
	files := 0
	err := filepath.WalkDir(b.dir, func(path string, d fs.DirEntry, err error) error {
		if canceled := ctx.Err(); canceled != nil {
			return canceled
		}
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("artifact storage contains a special file or symlink")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		bytes += info.Size()
		files++
		return nil
	})
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		b.bytes, b.files = bytes, files
	}
	return err
}
func (b *Budget) Write(ctx context.Context, relative string, data []byte) error {
	return b.WriteBatch([]Publication{{Context: ctx, Path: relative, Data: data}})[0]
}

// Publication owns no buffers: the caller keeps Data immutable until return.
// Each item carries its original evidence deadline, including queue residence.
type Publication struct {
	Context context.Context
	Path    string
	Data    []byte
}

// Bound lock residence and avoid starving other campaigns on the shared disk.
const MaxBatchFiles = 16

// WriteBatch individually syncs and renames each file, then syncs each affected
// campaign directory and the root once. Success is reported only after all
// required syncs. Paths must be distinct: multiple versions belong to separate
// calls so an earlier READY receipt cannot describe a later file's contents.
// Results correspond to inputs; a batch is not an all-or-nothing transaction.
func (b *Budget) WriteBatch(items []Publication) []error {
	b.mu.Lock()
	defer b.mu.Unlock()
	results := make([]error, len(items))
	if len(items) == 0 {
		return results
	}
	if len(items) > MaxBatchFiles {
		for i := range results {
			results[i] = errors.New("artifact batch exceeds file limit")
		}
		return results
	}
	root, err := os.OpenRoot(b.dir)
	if err != nil {
		for i := range results {
			results[i] = err
		}
		return results
	}
	defer func() { _ = root.Close() }()
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		// Check aliases such as campaign/./finding before any file is changed.
		name := filepath.Clean(item.Path)
		if seen[name] {
			for i := range results {
				results[i] = errors.New("duplicate artifact destination in batch")
			}
			return results
		}
		seen[name] = true
	}
	directories := make(map[string]error)
	renamed := make(map[int]string)
	for i, item := range items {
		if item.Context == nil {
			results[i] = errors.New("artifact context required")
			continue
		}
		if err := item.Context.Err(); err != nil {
			results[i] = err
			continue
		}
		campaign, err := publicationDirectory(item.Path, item.Data)
		if err != nil {
			results[i] = err
			continue
		}
		// Reserve the full staging file while its predecessor is still on disk.
		if int64(len(item.Data)) > b.maxBytes-b.bytes || b.files >= b.maxFiles {
			results[i] = model.ErrStorageLimit
			continue
		}
		old, oldErr := root.Lstat(item.Path)
		if oldErr == nil && !old.Mode().IsRegular() {
			results[i] = errors.New("invalid artifact destination")
			continue
		}
		results[i] = writeAndRename(item.Context, root, campaign, item.Path, item.Data)
		// Reconcile even when a later directory sync fails: renamed evidence
		// consumes retained capacity independently of its publication receipt.
		if now, statErr := root.Lstat(item.Path); statErr == nil && now.Mode().IsRegular() {
			if oldErr == nil {
				b.bytes += now.Size() - old.Size()
			} else {
				b.bytes += now.Size()
				b.files++
			}
		}
		if results[i] == nil {
			renamed[i] = campaign
			directories[campaign] = nil
		}
	}
	if len(renamed) == 0 {
		return results
	}
	syncDirectory := b.syncDirectory
	if syncDirectory == nil {
		syncDirectory = syncPublicationDirectory
	}
	for name := range directories {
		directories[name] = syncDirectory(root, name)
	}
	parentErr := syncDirectory(root, ".")
	for i, campaign := range renamed {
		switch {
		case directories[campaign] != nil:
			results[i] = directories[campaign]
		case parentErr != nil:
			results[i] = parentErr
		case items[i].Context.Err() != nil:
			results[i] = items[i].Context.Err()
		default:
			removed, err := removeLegacyTemporary(root, items[i].Path)
			results[i] = err
			// Startup counts legacy staging files until cleanup actually succeeds.
			if removed != nil && removed.Mode().IsRegular() {
				b.bytes -= removed.Size()
				b.files--
			}
		}
	}
	return results
}

// CleanupTemporary removes only this publisher's recognizable staging files.
// The CLI calls it after obtaining exclusive runtime ownership, before writes.
func CleanupTemporary(dir string) error {
	return CleanupTemporaryContext(context.Background(), dir)
}

// Cancellation stops further staging deletion instead of leaving an orphan walk.
func CleanupTemporaryContext(ctx context.Context, dir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if canceled := ctx.Err(); canceled != nil {
			return canceled
		}
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if len(name) == 45 && name[:9] == ".publish-" {
			if _, err := uuid.Parse(name[9:]); err != nil {
				return nil
			}
			// Removing a symlink itself never follows its target.
			if err := ctx.Err(); err != nil {
				return err
			}
			return os.Remove(path)
		}
		return nil
	})
}
