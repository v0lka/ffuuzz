package roles

import (
	"context"
	"testing"

	spark "github.com/v0lka/sp4rk/llm"
)

type contextCaller struct {
	runnerCallerFunc
	limit int
}

func (c contextCaller) ContextLimit() int { return c.limit }

func TestNativeRoleWindowMustMatchActualCallerContext(t *testing.T) {
	for _, window := range []int{8192, 32768} {
		req, answer := runnerFixture(t, "recon")
		req.ContextTokens = window
		calls := 0
		req.Caller = contextCaller{limit: 8192, runnerCallerFunc: func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
			calls++
			return runnerFinishResponse(t, answer), nil
		}}
		result, err := Run(context.Background(), req)
		if window == 8192 {
			if err != nil || result == nil || result.Outcome != "ready" || calls != 1 {
				t.Fatal("matching actual child context did not run native SDK", result, err, calls)
			}
		} else if err == nil || result != nil || calls != 0 {
			t.Fatal("mismatched child context reached a provider", result, err, calls)
		}
	}
}
