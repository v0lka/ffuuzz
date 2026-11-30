package planner

import (
	"context"
	"testing"

	spark "github.com/v0lka/sp4rk/llm"
)

type contextCaller struct {
	callerFunc
	limit int
}

func (c contextCaller) ContextLimit() int { return c.limit }

func TestNativePlannerWindowMustMatchActualCallerContext(t *testing.T) {
	for _, window := range []int{8192, 32768} {
		req := requestFixture()
		req.ContextTokens, req.OutputTokens = window, 1024
		calls := 0
		req.Caller = contextCaller{limit: 8192, callerFunc: func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
			calls++
			return finishResponse("The current interaction is finished."), nil
		}}
		result, err := RunInteraction(context.Background(), req)
		if window == 8192 {
			if err != nil || result.Outcome != OutcomeFinished || calls != 1 {
				t.Fatal("matching actual Planner context did not run native SDK", result, err, calls)
			}
		} else if err == nil || result != (RunResult{}) || calls != 0 {
			t.Fatal("mismatched Planner context reached a provider", result, err, calls)
		}
	}
}
