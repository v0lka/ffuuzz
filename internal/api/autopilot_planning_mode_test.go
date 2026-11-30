package api

import (
	"context"
	"net/http"
	"testing"

	"ffuuzz/internal/autopilot/contract"
)

func TestAutopilotAPICreatePreservesPlanningMode(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       contract.PlanningMode
	}{
		{"legacy omission", `{"goal":"Inspect saved traffic","backend_id":"local"}`, contract.PlanningModeUnrestricted},
		{"explicit empty", `{"goal":"Inspect saved traffic","backend_id":"local","planning_mode":""}`, contract.PlanningModeUnrestricted},
		{"saved analysis", `{"goal":"Inspect saved traffic","backend_id":"local","planning_mode":"saved_analysis"}`, contract.PlanningModeSavedAnalysis},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			f := &autopilotAPIFixture{command: func(_ context.Context, kind, id, key string, body any) (contract.AutopilotCommandResult, error) {
				calls++
				req, ok := body.(contract.AutopilotCreateRequest)
				if !ok || req.PlanningMode != tc.want || kind != "create" || id != "" || key != autopilotTestKey {
					t.Fatalf("create intent changed at the transport boundary: %#v", body)
				}
				return contract.AutopilotCommandResult{Accepted: true, Journaled: true, Receipt: &contract.AutopilotReceipt{TaskID: autopilotTestID}}, nil
			}}
			s := newTestServer(t, func(cfg *testServerConfig) { cfg.Autopilot = f })
			out := autopilotAPIRequest(s, "POST", "", tc.body)
			if out.Code != http.StatusCreated || calls != 1 {
				t.Fatal(out.Code, out.Body.String(), calls)
			}
		})
	}
}

func TestAutopilotAPIRejectsAmbiguousPlanningMode(t *testing.T) {
	calls := 0
	f := &autopilotAPIFixture{command: func(context.Context, string, string, string, any) (contract.AutopilotCommandResult, error) {
		calls++
		return contract.AutopilotCommandResult{}, nil
	}}
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Autopilot = f })
	for _, body := range []string{
		`{"planning_mode":null}`,
		`{"planning_mode":true}`,
		`{"planning_mode":1}`,
		`{"planning_mode":[]}`,
		`{"Planning_mode":"saved_analysis"}`,
		`{"planning_Mode":"saved_analysis"}`,
		`{"planning_mode":"saved_analysis","planning_mode":""}`,
		`{"planning_mode":"saved_analysis","PlanningMode":""}`,
	} {
		out := autopilotAPIRequest(s, "POST", "", body)
		if out.Code != http.StatusBadRequest {
			t.Fatalf("ambiguous planning intent accepted: %s: status=%d body=%s", body, out.Code, out.Body.String())
		}
	}
	for _, command := range []string{"configure", "start"} {
		out := autopilotAPIRequest(s, "POST", "/"+autopilotTestID+"/"+command, `{"planning_mode":"saved_analysis"}`)
		if out.Code != http.StatusBadRequest {
			t.Fatal("planning mode accepted after task creation", command, out.Code, out.Body.String())
		}
	}
	if calls != 0 {
		t.Fatal("ambiguous planning intent reached the application", calls)
	}
}
