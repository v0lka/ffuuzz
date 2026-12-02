package engine

import (
	"fmt"
	"strings"
	"testing"
)

func TestResponseNoveltyIgnoresValuesAndRewardsShape(t *testing.T) {
	tracker := NewSeedInterestTracker()
	if tracker.RecordObservation("seed", "GET /users", 200, []byte(`{"id":1,"items":[{"name":"alice"}]}`)) <= 0 {
		t.Fatal("first observation must be novel")
	}
	if got := tracker.RecordObservation("seed", "GET /users", 200, []byte(`{"items":[{"name":"bob"},{"name":"eve"}],"id":999}`)); got != 0 {
		t.Fatalf("changing values/order/array length rewarded: %v", got)
	}
	if tracker.RecordObservation("seed", "GET /users", 200, []byte(`{"id":"1","items":[{"name":"bob"}]}`)) <= 0 {
		t.Fatal("changed type must be novel")
	}
	if tracker.RecordObservation("seed", "GET /other", 200, []byte(`{"id":1,"items":[{"name":"alice"}]}`)) <= 0 {
		t.Fatal("different original endpoint must have independent shapes")
	}
}

func TestResponseNoveltyNormalizesErrorsAndBoundsState(t *testing.T) {
	tracker := NewSeedInterestTracker()
	tracker.RecordObservation("seed", "GET /users", 500, []byte(`{"error":{"message":"User 'alice' failed at 123","code":"DATABASE_ERROR"},"request_id":"first"}`))
	if got := tracker.RecordObservation("seed", "GET /users", 500, []byte(`{"request_id":"second","error":{"code":"DATABASE_ERROR","message":"User 'bob' failed at 456"}}`)); got != 0 {
		t.Fatalf("volatile error values rewarded: %v", got)
	}
	if got := tracker.RecordObservation("seed", "GET /users", 500, []byte(`{"error":{"message":"User 'bob' failed at 456","code":"AUTH_ERROR"},"request_id":"second"}`)); got <= 0 {
		t.Fatal("distinct diagnostic code must be novel")
	}
	for i := 0; i < 1000; i++ {
		tracker.RecordObservation("seed", "GET /users", 500, fmt.Appendf(nil, `{"key_%d":true,"error":"error_%c"}`, i, rune(1000+i)))
	}
	stats := tracker.scores["seed"]
	if len(stats.errorSigs) > maxSeedNovelty || len(stats.shapeSigs) > maxSeedNovelty || tracker.GetInterest("seed") > 64 {
		t.Fatal("novelty retained unbounded state or weight")
	}
	if tracker.RecordObservation("seed", "GET /users", 0, []byte("failed")) != 0 {
		t.Fatal("non-HTTP status rewarded")
	}
}

func TestResponseShapeRejectsIncompleteExpensiveOrBinaryDocuments(t *testing.T) {
	for _, text := range []string{`{"x":`, `{} {}`, string([]byte{255, 0}), strings.Repeat("[", 40) + "1" + strings.Repeat("]", 40), `"` + strings.Repeat("x", maxNoveltyBody) + `"`} {
		if got := responseShape([]byte(text)); got != "" {
			t.Fatalf("unexpected shape for invalid/budgeted input: %s", got)
		}
	}
	if responseShape([]byte(`{"x":[1,"s",null]}`)) != responseShape([]byte(`{"x":[null,"other",2,3]}`)) {
		t.Fatal("array union should ignore order and repetitions")
	}
}
