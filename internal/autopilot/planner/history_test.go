package planner

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"
)

func TestAuthorityHistoryPreservesGoalsEvidenceAndCompleteUserGuidance(t *testing.T) {
	state := &decisionState{}
	old := `{"goal_version":1,"plan_version":1,"new_step_ids":["old-id"],"user_messages":[{"id":"user-1","text":"Keep every required check & the original scope"}]}`
	latest := `{"goal_version":1,"plan_version":2,"new_step_ids":["new-id"],"user_messages":[]}`
	state.rememberBoundary(old)
	state.rememberBoundary(latest)
	unregistered := `{"goal_version":1,"plan_version":0,"user_messages":[{"text":"Unregistered user JSON"}]}`
	messages := []spark.Message{{Role: "system", Content: "Host instructions"}, {Role: "user", Content: "Original immutable goal"}, {Role: "user", Content: old}, {Role: "tool", Content: old}, {Role: "user", Content: unregistered}, {Role: "user", Content: latest}}
	before, _ := json.Marshal(messages)
	out := state.currentAuthorityHistory(messages)
	after, _ := json.Marshal(messages)
	if string(before) != string(after) || len(out) != len(messages) {
		t.Fatal("history projection mutated SDK memory or unregistered/user/tool data")
	}
	for _, index := range []int{0, 1, 3, 4, 5} {
		if !reflect.DeepEqual(out[index], messages[index]) {
			t.Fatal("history projection changed goal, unregistered or tool data", index)
		}
	}
	var original, projected map[string]json.RawMessage
	if json.Unmarshal([]byte(old), &original) != nil || json.Unmarshal([]byte(out[2].Content), &projected) != nil || len(projected) != 1 {
		t.Fatal("old packet was not reduced to its complete guidance")
	}
	var a, b any
	_ = json.Unmarshal(original["user_messages"], &a)
	_ = json.Unmarshal(projected["user_messages"], &b)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("history projection lost or changed delivered user guidance")
	}
}

func TestNativePlannerUsesOneFreshAuthorityPacketAcrossReadDecisions(t *testing.T) {
	req := requestFixture()
	req.Input = "Original immutable goal"
	calls, boundaries, acknowledgements := 0, 0, 0
	req.Boundary = func(context.Context) (string, func() error, error) {
		boundaries++
		messages := []map[string]string{}
		if boundaries == 1 {
			messages = append(messages, map[string]string{"id": "guidance-1", "text": "Preserve this required user instruction"})
		}
		raw, _ := json.Marshal(map[string]any{"goal_version": 1, "plan_version": 1, "phase": "executing", "user_messages": messages, "new_step_ids": []string{strings.Repeat("a", 36)}})
		return string(raw), func() error { acknowledgements++; return nil }, nil
	}
	req.Tools = []tools.Tool{readTool("get_task_context", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
		return tools.ToolResult{Content: `{"state":"running"}`}, nil
	})}
	req.Caller = callerFunc(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		calls++
		packets, guidance, goals := 0, 0, 0
		for _, message := range request.Messages {
			if message.Role != "user" {
				continue
			}
			packets += strings.Count(message.Content, `"new_step_ids"`)
			guidance += strings.Count(message.Content, "Preserve this required user instruction")
			if message.Content == req.Input {
				goals++
			}
		}
		if packets != 1 || guidance != 1 || goals != 1 {
			t.Fatal("native history repeated stale authority or lost the original goal/guidance", calls, packets, guidance, goals)
		}
		if calls < 3 {
			return response("get_task_context", `{"page":0}`), nil
		}
		return finishResponse("The inspected work remains pending."), nil
	})
	result, err := RunInteraction(context.Background(), req)
	if err != nil || result.Outcome != OutcomeFinished || calls != 3 || acknowledgements != 3 {
		t.Fatal("history projection changed native finish/ACK semantics", result, err, calls, acknowledgements)
	}
}
