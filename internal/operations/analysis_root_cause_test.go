package operations

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

type rootCauseAnalyzer func(*model.FindingEvidence) (*model.LLMAnalysis, error)

func (a rootCauseAnalyzer) AnalyzeEvidence(_ context.Context, e *model.FindingEvidence) (*model.LLMAnalysis, error) {
	return a(e)
}

type rootCauseHistory struct{ runs []model.AnalysisRun }

func (h *rootCauseHistory) BeginAnalysis(_ context.Context, _ string, r model.AnalysisRun) error {
	h.runs = append(h.runs, r)
	return nil
}
func (h *rootCauseHistory) FinishAnalysis(_ context.Context, r model.AnalysisRun) error {
	for i := range h.runs {
		if h.runs[i].ID == r.ID {
			input := h.runs[i].Input
			h.runs[i] = r
			h.runs[i].Input = input
		}
	}
	return nil
}
func (*rootCauseHistory) ListAnalyses(context.Context, string, int, int) ([]model.AnalysisRun, error) {
	return nil, nil
}
func (*rootCauseHistory) GetAnalysis(context.Context, string, string) (*model.AnalysisRun, error) {
	return nil, nil
}

func operationRootCause() *model.LLMRootCause {
	return &model.LLMRootCause{Category: model.RootCauseDatabaseError, Confidence: .6, Summary: "PRIVATE_ROOT_CAUSE_PROSE", Evidence: []model.RootCauseReference{{Source: "candidate_response.body.diagnostics[0]", Marker: "sqlstate"}}}
}

// Custom analyzers cannot fabricate a reference by editing their input in place.
func TestRootCauseOperationUsesAcceptedSnapshotAndTerminalHistory(t *testing.T) {
	for _, mutate := range []bool{false, true} {
		t.Run(map[bool]string{false: "valid", true: "mutated_input"}[mutate], func(t *testing.T) {
			history := &rootCauseHistory{}
			var calls int
			service := NewEphemeral(Config{AnalysisHistory: history, Analyzer: rootCauseAnalyzer(func(e *model.FindingEvidence) (*model.LLMAnalysis, error) {
				calls++
				root := operationRootCause()
				if mutate {
					e.CandidateResponse.Body.Diagnostics[0] = "xml parse error"
					root.Category, root.Evidence[0].Marker = model.RootCauseXMLProcessingError, "xml parse error"
				}
				return &model.LLMAnalysis{Classification: "Unconfirmed Indicator", RootCause: root}, nil
			})})
			defer func() { _ = service.Close(context.Background()) }()
			e := &model.FindingEvidence{SchemaVersion: 3, State: "ready", CandidateResponse: &model.EvidenceResponse{Status: 500, Body: model.EvidenceBody{State: "values_omitted", Diagnostics: []string{"sqlstate"}}}}
			a, err := service.runAnalysis(context.Background(), &model.Finding{ID: "finding", CampaignID: "campaign"}, preparedAnalysisEvidence(e))
			if calls != 1 || len(history.runs) != 1 || !strings.Contains(string(history.runs[0].Input), "sqlstate") || strings.Contains(string(history.runs[0].Input), "xml parse error") {
				t.Fatal("accepted input changed or model repeated")
			}
			if mutate {
				if a != nil || PublicError(err).Code != "LLM_INVALID_ROOT_CAUSE" || history.runs[0].Status != "failed" || history.runs[0].Analysis != nil {
					t.Fatal("fabricated result persisted", a, err)
				}
				return
			}
			if err != nil || !a.RootCause.Advisory || a.RootCause.State != "hypothesis" || history.runs[0].Status != "succeeded" {
				t.Fatal("grounded result missing", a, err)
			}
		})
	}
}

// Every public shape stays typed while excluding prose and arbitrary saved fields.
func TestRootCauseRedactionAcrossDirectNestedAndFindingShapes(t *testing.T) {
	root := operationRootCause()
	root.SchemaVersion, root.Advisory, root.State = 1, true, "hypothesis"
	root.Limitations = []string{"PRIVATE_LIMITATION"}
	analysis := &model.LLMAnalysis{RootCause: root}
	finding := model.Finding{LLMAnalysis: analysis}
	before, _ := json.Marshal(finding)
	for _, value := range []any{root, *root, analysis, finding, map[string]any{"analysis": analysis}, model.AnalysisRun{Analysis: analysis}} {
		data, err := SanitizeJSON(value)
		if err != nil || strings.Contains(string(data), "PRIVATE_") || !strings.Contains(string(data), `"category":"database_error"`) || !strings.Contains(string(data), "sqlstate") {
			t.Fatal("private prose escaped or safe evidence disappeared", string(data), err)
		}
		var decoded any
		if json.Unmarshal(data, &decoded) != nil {
			t.Fatal("invalid serialized result")
		}
		again, err := SanitizeJSON(decoded)
		var decodedAgain any
		if err != nil || json.Unmarshal(again, &decodedAgain) != nil || !reflect.DeepEqual(decoded, decodedAgain) {
			t.Fatal("repeated projection changed result", err)
		}
	}
	out, err := SanitizeFinding(finding)
	if err != nil || out.LLMAnalysis.RootCause.Summary != "[redacted]" || out.LLMAnalysis.RootCause.Category != model.RootCauseDatabaseError {
		t.Fatal("typed finding lost root-cause shape", err)
	}
	after, _ := json.Marshal(finding)
	if string(before) != string(after) {
		t.Fatal("redaction edited local analysis")
	}
	for _, invalid := range []any{"PRIVATE_TEXT", []string{"PRIVATE_ARRAY"}, map[string]any{"category": "PRIVATE_CATEGORY", "summary": "PRIVATE_SUMMARY"}} {
		data, err := SanitizeJSON(map[string]any{"root_cause": invalid})
		if err != nil || strings.Contains(string(data), "PRIVATE_") {
			t.Fatal("invalid saved shape escaped", err)
		}
	}
}

// Provider validation failures retain their safe public code and no result.
func TestRootCauseProviderFailureIsRecordedWithoutPrivateText(t *testing.T) {
	history := &rootCauseHistory{}
	service := NewEphemeral(Config{AnalysisHistory: history, Analyzer: rootCauseAnalyzer(func(*model.FindingEvidence) (*model.LLMAnalysis, error) {
		return nil, errors.New("PRIVATE_PROVIDER_FAILURE")
	})})
	defer func() { _ = service.Close(context.Background()) }()
	_, err := service.runAnalysis(context.Background(), &model.Finding{ID: "finding"}, preparedAnalysisEvidence(&model.FindingEvidence{State: "ready"}))
	data, _ := json.Marshal(history.runs)
	if err == nil || len(history.runs) != 1 || history.runs[0].Status != "failed" || strings.Contains(string(data), "PRIVATE_PROVIDER_FAILURE") {
		t.Fatal("provider failure or history leaked data")
	}
}
