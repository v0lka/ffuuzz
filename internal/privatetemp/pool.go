package privatetemp

import (
	"context"
	"errors"
	"os"
	"sync"
)

var ErrLimit = errors.New("temporary storage budget reached")

// Pool bounds simultaneous descriptors and reserved bytes across one runtime.
type Pool struct {
	mu       sync.Mutex
	slots    int
	bytes    int64
	maxSlots int
	maxBytes int64
	maxFile  int64
}

func NewPool(slots int, bytes, maxFile int64) *Pool {
	return &Pool{maxSlots: slots, maxBytes: bytes, maxFile: maxFile}
}

type File struct {
	mu       sync.Mutex
	pool     *Pool
	file     *os.File
	ctx      context.Context
	size     int64
	reserved int64
	closed   bool
}

func (p *Pool) Create(ctx context.Context) (*File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	if p.slots >= p.maxSlots || p.maxFile <= 0 || p.maxFile > p.maxBytes-p.bytes {
		p.mu.Unlock()
		return nil, ErrLimit
	}
	// Reserve worst-case bytes before opening a cursor or writing private traffic.
	p.slots++
	p.bytes += p.maxFile
	p.mu.Unlock()
	f, err := New()
	if err != nil {
		p.release(p.maxFile)
		return nil, err
	}
	return &File{pool: p, file: f, ctx: ctx, reserved: p.maxFile}, nil
}
func (p *Pool) release(bytes int64) { p.mu.Lock(); defer p.mu.Unlock(); p.slots--; p.bytes -= bytes }
func (f *File) Write(b []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return 0, os.ErrClosed
	}
	if err := f.ctx.Err(); err != nil {
		return 0, err
	}
	if int64(len(b)) > f.reserved-f.size {
		return 0, ErrLimit
	}
	n, err := f.file.Write(b)
	f.size += int64(n)
	return n, err
}
func (f *File) Read(b []byte) (int, error) {
	if err := f.ctx.Err(); err != nil {
		return 0, err
	}
	return f.file.Read(b)
}
func (f *File) Seek(offset int64, whence int) (int64, error) { return f.file.Seek(offset, whence) }
func (f *File) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil
	}
	f.closed = true
	err := f.file.Close()
	f.pool.release(f.reserved)
	return err
}
