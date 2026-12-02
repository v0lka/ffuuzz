package recorder

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"ffuuzz/internal/model"
)

func TestJSONLQuotaConcurrentWritesAndRestartRetainCompleteRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "traffic.jsonl")
	row := &TxRecord{RequestID: "fixture", Method: "GET", URL: "http://fixture.invalid/", RespStatus: 200}
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(3 * (len(encoded) + 1))
	r, err := NewJSONL(path, limit)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := r.Record(row); err != nil && !errors.Is(err, model.ErrStorageLimit) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r, err = NewJSONL(path, limit)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Record(row); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal("restart reset recording quota", err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	count := 0
	for scanner.Scan() {
		if !json.Valid(scanner.Bytes()) {
			t.Fatal("partial JSONL record")
		}
		count++
	}
	if err := scanner.Err(); err != nil || count != 3 {
		t.Fatal("existing traffic lost", count, err)
	}
}
