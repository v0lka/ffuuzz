package db

import "testing"

// History and training must decode the same immutable rows without partial pages.
func TestDecodeFindingReviewsPreservesPageSemantics(t *testing.T) {
	empty, err := decodeFindingReviews(nil)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatal("empty page changed", empty, err)
	}
	rows, err := decodeFindingReviews([][]byte{[]byte(`{"finding_id":"second","revision":2,"label":"unknown"}`), []byte(`{"finding_id":"first","revision":1,"label":"true_positive"}`)})
	if err != nil || len(rows) != 2 || rows[0].FindingID != "second" || rows[0].Revision != 2 || rows[1].FindingID != "first" {
		t.Fatal("row identity or order changed", rows, err)
	}
	rows, err = decodeFindingReviews([][]byte{[]byte(`{"revision":1}`), []byte(`{"revision":`)})
	if err == nil || rows != nil {
		t.Fatal("corrupt page returned partial reviews", rows, err)
	}
}
