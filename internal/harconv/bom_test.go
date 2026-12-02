package harconv

import (
	"bytes"
	"testing"
)

func TestHARAcceptsOneLeadingUTF8BOMWithoutChangingArchiveIdentity(t *testing.T) {
	raw := harDocument(`{"method":"GET","url":"https://example.test/api"}`, `{"status":200,"content":{}}`)
	plain, _, err := Parse(raw, Options{})
	if err != nil {
		t.Fatal(err)
	}
	marked := append([]byte{0xef, 0xbb, 0xbf}, raw...)
	rows, stats, err := Parse(marked, Options{})
	if err != nil || len(rows) != 1 || stats.Imported != 1 {
		t.Fatal("valid BOM-prefixed HAR rejected", stats, err)
	}
	if rows[0].ID == plain[0].ID {
		t.Fatal("the original archive bytes no longer participate in identity")
	}
	repeated, _, err := Parse(marked, Options{})
	if err != nil || repeated[0].ID != rows[0].ID {
		t.Fatal("the same marked archive changed identity", err)
	}
	for _, invalid := range [][]byte{
		append([]byte{0xef, 0xbb, 0xbf}, marked...),
		append([]byte{' '}, marked...),
		append(marked, bytes.Repeat([]byte{' '}, (10<<20)-len(raw))...),
	} {
		if _, _, err := Parse(invalid, Options{}); err == nil {
			t.Fatal("accepted a second, misplaced or oversized BOM-prefixed document")
		}
	}
}
