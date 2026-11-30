package recorder

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestJSONLPrivatePermissionsAndAppend(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing bool
		symlink  bool
	}{
		{name: "new"},
		{name: "existing_world_readable", existing: true},
		{name: "symlink", existing: true, symlink: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "traffic.jsonl")
			initial := []byte(nil)
			if tc.existing {
				initial = []byte("{\"request_id\":\"old\"}\n")
				if err := os.WriteFile(target, initial, 0644); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(target, 0644); err != nil {
					t.Fatal(err)
				}
			}
			path := target
			if tc.symlink {
				path = filepath.Join(filepath.Dir(target), "linked.jsonl")
				if err := os.Symlink("traffic.jsonl", path); err != nil {
					t.Fatal(err)
				}
			}
			rec, err := NewJSONL(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rec.Close() }()
			if err := rec.Record(&TxRecord{RequestID: "new", Method: "GET", URL: "http://example.test/path"}); err != nil {
				t.Fatal(err)
			}
			if err := rec.Close(); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(target)
			if err != nil {
				t.Fatal(err)
			}
			if mode := info.Mode().Perm(); mode != 0600 {
				t.Fatalf("recorded traffic permissions=%#o, want 0600", mode)
			}
			data, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.HasPrefix(data, initial) {
				t.Fatal("existing recorded traffic was overwritten")
			}
			var tx TxRecord
			if err := json.Unmarshal(bytes.TrimSpace(data[len(initial):]), &tx); err != nil {
				t.Fatal(err)
			}
			if tx.RequestID != "new" || tx.URL != "http://example.test/path" {
				t.Fatal("new exchange was not appended correctly")
			}
			if tc.symlink {
				link, err := os.Lstat(path)
				if err != nil || link.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("recording symlink was replaced: error=%v", err)
				}
			}
		})
	}
}
