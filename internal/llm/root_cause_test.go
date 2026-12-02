package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

const databaseRootJSON = `{"category":"database_error","confidence":0.55,"summary":"A database error marker is present; the cause is unverified.","evidence":[{"source":"candidate_response.body.diagnostics[0]","marker":"sqlstate"}]}`

func analysisWithRootJSON(root string) string {
	index := strings.LastIndex(validAnalysis, `,"root_cause":`)
	return validAnalysis[:index] + `,"root_cause":` + root + `}`
}

// Each nested object rejects duplicate, unfamiliar and contradictory fields.
func TestRootCauseStrictResponseParsing(t *testing.T) {
	legacy := validAnalysis[:strings.LastIndex(validAnalysis, `,"root_cause":`)] + `}`
	cases := map[string]string{
		"legacy_new_response": legacy,
		"missing_object":      analysisWithRootJSON(`null`),
		"array_object":        analysisWithRootJSON(`[]`),
		"duplicate_category":  analysisWithRootJSON(strings.Replace(databaseRootJSON, `"category":"database_error"`, `"category":"database_error","category":"unknown"`, 1)),
		"unknown_field":       analysisWithRootJSON(strings.Replace(databaseRootJSON, `"category"`, `"Category"`, 1)),
		"forged_advisory":     analysisWithRootJSON(strings.TrimSuffix(databaseRootJSON, `}`) + `,"advisory":false}`),
		"null_confidence":     analysisWithRootJSON(strings.Replace(databaseRootJSON, `0.55`, `null`, 1)),
		"string_confidence":   analysisWithRootJSON(strings.Replace(databaseRootJSON, `0.55`, `"0.55"`, 1)),
		"wrong_category":      analysisWithRootJSON(strings.Replace(databaseRootJSON, `database_error`, `SQL Injection`, 1)),
		"null_evidence":       analysisWithRootJSON(`{"category":"unknown","confidence":0,"summary":"Unknown","evidence":null}`),
		"duplicate_source":    analysisWithRootJSON(strings.Replace(databaseRootJSON, `"marker":"sqlstate"`, `"marker":"sqlstate","source":"samples[0].body.diagnostics[0]"`, 1)),
		"reference_field":     analysisWithRootJSON(strings.Replace(databaseRootJSON, `"marker":"sqlstate"`, `"marker":"sqlstate","file":"PRIVATE_FILE"`, 1)),
		"bad_path":            analysisWithRootJSON(strings.Replace(databaseRootJSON, `candidate_response.body.diagnostics[0]`, `http://PRIVATE_HOST`, 1)),
		"unknown_confident":   analysisWithRootJSON(`{"category":"unknown","confidence":0.1,"summary":"Unknown","evidence":[]}`),
		"unknown_with_refs":   analysisWithRootJSON(strings.Replace(strings.Replace(databaseRootJSON, `database_error`, `unknown`, 1), `0.55`, `0`, 1)),
		"nul":                 analysisWithRootJSON(strings.Replace(databaseRootJSON, `A database error`, `A\u0000database error`, 1)),
		"too_large_summary":   analysisWithRootJSON(strings.Replace(databaseRootJSON, `A database error marker is present; the cause is unverified.`, strings.Repeat("x", 2049), 1)),
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			result, err := parseAnalysisJSON(content)
			if err == nil || result != nil || strings.Contains(err.Error(), "PRIVATE_") {
				t.Fatal("invalid root cause accepted or input leaked", err)
			}
		})
	}
	result, err := parseAnalysisJSON(analysisWithRootJSON(databaseRootJSON))
	if err != nil || result.RootCause.Category != model.RootCauseDatabaseError {
		t.Fatal("valid structured hypothesis rejected", err)
	}
}

// All production protocol adapters share grounding and default-deny preparation.
func TestRootCauseProviderAdaptersAndTriager(t *testing.T) {
	for _, kind := range []string{"openai"} {
		t.Run(kind, func(t *testing.T) {
			p := fixtureProvider(t, kind, func(w http.ResponseWriter, r *http.Request) {
				data, err := io.ReadAll(io.LimitReader(r.Body, 128<<10))
				if err != nil || strings.Contains(string(data), "PRIVATE_") || !strings.Contains(string(data), "root_cause") || !strings.Contains(string(data), "sqlstate") {
					t.Error("private or incomplete analysis prompt")
				}
				_ = json.NewEncoder(w).Encode(providerEnvelope(kind, analysisWithRootJSON(databaseRootJSON), stopReason(kind)))
			}, 2*time.Second)
			triager := triage.NewLLMTriager(p, zerolog.Nop())
			finding := &model.Finding{Type: model.FindingServerError}
			payload := &model.ArtifactPayload{Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "POST", Path: "/PRIVATE_PATH", Headers: http.Header{"Authorization": {"PRIVATE_AUTH"}}}, Response: model.ResponseData{Status: 500, BodyB64: base64.StdEncoding.EncodeToString([]byte("SQLSTATE PRIVATE_DB_QUERY /PRIVATE_STACK_FILE"))}}}}}
			result, err := triager.AnalyzeFinding(context.Background(), finding, payload)
			if err != nil || result.RootCause == nil || result.RootCause.State != "hypothesis" || !result.RootCause.Advisory || result.RootCause.SchemaVersion != 1 || result.ModelUsed != kind+"/fixture-model" {
				t.Fatal("grounded result missing", result, err)
			}
			_, version := triager.AnalysisIdentity()
			if !strings.HasPrefix(version, "evidence-v3/") {
				t.Fatal("new prompt provenance missing")
			}
			// A real HTTP adapter must reject a valid-looking reference absent from input.
			_, err = p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{})
			if !errors.Is(err, triage.ErrInvalidRootCause) {
				t.Fatal("ungrounded provider response accepted", err)
			}
		})
	}
}

// Provider-owned schemas and prompt budgets evolve with the typed root-cause field.
func TestRootCauseSchemaAndPreviousOutputBudget(t *testing.T) {
	var schema struct {
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal([]byte(analysisSchema), &schema); err != nil || len(schema.Required) != 7 || schema.Properties["root_cause"] == nil {
		t.Fatal("Local schema omitted root-cause contract", err)
	}
	input := triage.LLMAnalysisRequest{PreviousAnalysis: &model.LLMAnalysis{RootCause: &model.LLMRootCause{Summary: strings.Repeat("x", maxPromptBytes+1)}}}
	if err := checkPromptInput(input); err == nil {
		t.Fatal("new previous-output fields bypassed the prompt budget")
	}
}
