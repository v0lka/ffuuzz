package store

import (
	"bytes"
	"ffuuzz/internal/config"
	"fmt"
	"github.com/rs/zerolog"
	"os"
	"path/filepath"
	"testing"
)

func TestLeafCacheIsMemoryBoundedAndRetainsRootCA(t *testing.T) {
	dir := t.TempDir()
	cfg := config.CertCacheConfig{CertDir: dir, MaxEntries: 2}
	cs, err := NewCertStore(cfg, config.TLSConfig{}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	before := append([]byte(nil), cs.RootCAPEM()...)
	for i := 0; i < 7; i++ {
		if _, err := cs.GetCertFor(fmt.Sprintf("leaf-%d.invalid", i)); err != nil {
			t.Fatal(err)
		}
		if cs.cache.Len() > 2 {
			t.Fatal("leaf memory budget exceeded")
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "leaf")); !os.IsNotExist(err) {
		t.Fatal("leaf persistence was recreated", err)
	}
	restarted, err := NewCertStore(cfg, config.TLSConfig{}, zerolog.Nop())
	if err != nil || !bytes.Equal(before, restarted.RootCAPEM()) {
		t.Fatal("installation CA changed", err)
	}
}
func TestLeafGenerationLeavesLegacyFilesUntouched(t *testing.T) {
	dir := t.TempDir()
	cs := newDiskCertStore(t, dir)
	legacy := filepath.Join(dir, "leaf")
	if err := os.Mkdir(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(legacy, "legacy.key")
	if err := os.WriteFile(path, []byte("legacy fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.GetCertFor("fresh.invalid"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "legacy fixture" {
		t.Fatal("legacy data changed", err)
	}
	entries, err := os.ReadDir(legacy)
	if err != nil || len(entries) != 1 {
		t.Fatal("unused cache was written", err)
	}
}
