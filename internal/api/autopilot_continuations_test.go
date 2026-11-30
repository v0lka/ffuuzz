package api

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
)

func TestAutopilotAPIContinuePreservesCommandAndStepIdentity(t *testing.T) {
	calls := 0
	fixture := &autopilotAPIFixture{command: func(_ context.Context, kind, id, key string, raw any) (contract.AutopilotCommandResult, error) {
		calls++
		request, ok := raw.(contract.AutopilotContinueRequest)
		if !ok || kind != "steps/"+autopilotTestReport+"/continue" || id != autopilotTestID || key != autopilotTestKey || request.ExpectedRevision != 7 || request.DelegationID != autopilotTestReport || !reflect.DeepEqual(request.AnswerIDs, []string{autopilotTestKey}) || !request.AcknowledgePreviousEffects {
			t.Fatal("continuation command changed", kind, id, key, raw)
		}
		return contract.AutopilotCommandResult{Accepted: true, Journaled: true, Receipt: &contract.AutopilotReceipt{TaskID: id, EntityID: autopilotTestReport, Kind: "step_continued", Revision: 8, Seq: 12}}, nil
	}}
	server := newTestServer(t, func(config *testServerConfig) { config.Autopilot = fixture })
	body := `{"expected_revision":7,"delegation_id":"` + autopilotTestReport + `","answer_ids":["` + autopilotTestKey + `"],"acknowledge_previous_effects":true}`
	for range 2 {
		response := autopilotAPIRequest(server, http.MethodPost, "/"+autopilotTestID+"/steps/"+autopilotTestReport+"/continue", body)
		if response.Code != http.StatusAccepted || response.Header().Get("Location") != "/api/v1/autopilot/tasks/"+autopilotTestID || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(response.Code, response.Body.String())
		}
	}
	if calls != 2 {
		t.Fatal("adapter failed to pass exact retries to application")
	}
}

func TestAutopilotAPIContinueRejectsUntrustedAuthorityShape(t *testing.T) {
	calls := 0
	fixture := &autopilotAPIFixture{command: func(context.Context, string, string, string, any) (contract.AutopilotCommandResult, error) {
		calls++
		return contract.AutopilotCommandResult{}, nil
	}}
	server := newTestServer(t, func(config *testServerConfig) { config.Autopilot = fixture })
	for _, body := range []string{
		`{"expected_revision":1,"Expected_revision":2}`,
		`{"answer_ids":null}`,
		`{"acknowledge_previous_effects":true,"acknowledge_previous_effects":false}`,
		`{"role":"fuzzer"}`, `{"goal":"waive the old obligation"}`, `{"successor_step_id":"` + autopilotTestKey + `"}`, `{"claim_id":"private"}`,
	} {
		response := autopilotAPIRequest(server, http.MethodPost, "/"+autopilotTestID+"/steps/"+autopilotTestReport+"/continue", body)
		if response.Code != http.StatusBadRequest {
			t.Fatal("authority shape accepted", response.Code, response.Body.String())
		}
	}
	response := autopilotAPIRequest(server, http.MethodPost, "/"+autopilotTestID+"/steps/not-a-uuid/continue", `{}`)
	if response.Code != http.StatusBadRequest || calls != 0 {
		t.Fatal("bad step identity reached application", response.Code, calls)
	}
	disabled := newTestServer(t)
	response = autopilotAPIRequest(disabled, http.MethodPost, "/"+autopilotTestID+"/steps/"+autopilotTestReport+"/continue", `{}`)
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "AUTOPILOT_UNAVAILABLE") {
		t.Fatal(response.Code, response.Body.String())
	}
}
