package anomaly

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/model"
)

func TestServerErrorStatusRangeAndProvenance(t *testing.T) {
	for _, status := range []int{0, 200, 400, 499, 500, 501, 503, 599, 600, 999} {
		r := makeResult(status, 20, nil, []byte("error"))
		hits := (&ServerErrorDetector{}).Detect(makeExchange("GET", "/target"), r, &BaselineEntry{StatusCode: 503}, model.AnomalyConfig{Detect5xx: true})
		want := status >= 500 && status <= 599
		if (len(hits) == 1) != want {
			t.Fatalf("status=%d hits=%+v", status, hits)
		}
		if want && (hits[0].Details.BaselineStatus != 503 || hits[0].Details.TimeoutMs != 3000 || string(hits[0].ResultBody) != "error") {
			t.Fatal("lost status/budget/response evidence")
		}
	}
	for _, kind := range []string{"unsent", "cancelled", "deadline", "body error"} {
		r := makeResult(500, 20, nil, nil)
		switch kind {
		case "unsent":
			r.RequestSent = false
		case "cancelled":
			r.ContextErr = context.Canceled
		case "deadline":
			r.ContextErr = context.DeadlineExceeded
		case "body error":
			r.Err = errors.New("incomplete body")
		}
		if hits := (&ServerErrorDetector{}).Detect(makeExchange("GET", "/target"), r, nil, model.AnomalyConfig{Detect5xx: true}); len(hits) != 0 {
			t.Fatalf("%s produced 5xx hit", kind)
		}
	}
}
