package privatetemp

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestPoolBoundsFilesBytesAndReleasesExactlyOnce(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	p := NewPool(2, 8, 4)
	a, err := p.Create(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := a.Close(); err != nil {
			t.Error(err)
		}
	}()
	b, err := p.Create(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := p.Create(context.Background()); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	if n, err := a.Write([]byte("1234")); err != nil || n != 4 {
		t.Fatal(n, err)
	}
	if n, err := a.Write([]byte("5")); !errors.Is(err, ErrLimit) || n != 0 {
		t.Fatal(n, err)
	}
	// Sensitive bytes have no filesystem name even before normal cleanup.
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	c, err := p.Create(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Create(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
