package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type redactionArtifactStore struct{ receipt model.Artifact }

const (
	privateTraffic  = "PRIVATE_MCP_TRAFFIC_CANARY"
	privatePointer  = "PRIVATE_MCP_POINTER_CANARY"
	privateCallback = "PRIVATE_MCP_CALLBACK_CANARY"
)

func (s redactionArtifactStore) GetByFindingID(context.Context, string) (*model.Artifact, error) {
	copy := s.receipt
	return &copy, nil
}

// The same private traffic reaches findings, replay artifacts and recordings.
func redactionFixture(t *testing.T) (*Server, string, string, string, string) {
	t.Helper()
	const private = privateTraffic
	campaignID, findingID, artifactID, recordingID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	details := model.FindingDetails{HTTPStatus: 200, RuleID: "latency", HeaderName: "X-Debug-Token", HeaderChange: "added", ObservedHeaderValue: private, BaselineHeaderValue: private, ReflectionContext: private, ReflectedInput: private, RegexPattern: private, NewJSONKeys: []string{private}, JSONTypeChanges: []string{private}, FormalEvidence: &model.FormalEvidence{Runs: 3, MatchedRuns: 3, Samples: []model.FormalSample{{Role: "candidate", Response: &model.ResponseCapture{BodyB64: base64.StdEncoding.EncodeToString([]byte(private)), ObservedBytes: 128}}}}}
	finding := model.Finding{ID: findingID, CampaignID: campaignID, ArtifactID: artifactID, Type: model.FindingHeaderChange, Status: model.FindingConfirmed, Details: details, ReproduceStatus: string(model.ReproduceConfirmed)}
	finding.RunID = uuid.NewString()
	// Root-cause references remain visible; generated prose stays local on every path.
	finding.LLMAnalysis = &model.LLMAnalysis{RootCause: &model.LLMRootCause{SchemaVersion: 1, Advisory: true, State: "hypothesis", Category: model.RootCauseDatabaseError, Confidence: .5, Summary: private, Evidence: []model.RootCauseReference{{Source: "candidate_response.body.diagnostics[0]", Marker: "sqlstate"}}, Limitations: []string{private}}}
	recording := model.RecordingSession{ID: recordingID, Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/reset/" + private, Query: private + "&view=short&" + private + "%3D%3D", Headers: http.Header{"X-Debug-Token": {private}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(private)), SchemaHints: []model.ParameterHint{{Name: "q", Enum: []string{private}}}}}}}
	anomaly := model.AnomalyConfig{
		DetectDiff: true, RegexPatterns: []string{private}, ReflectionMarker: private,
		DiffIgnoreJSONPaths: []string{"/accounts/" + privatePointer},
	}
	payload := model.ArtifactPayload{
		FindingID: findingID, CampaignID: campaignID, Session: recording,
		FailureCriterion:    model.FailureCriterion{Type: finding.Type, FormalDetails: &details},
		FormalAnomalyConfig: &anomaly, FormalExtractionRules: []model.ExtractionRule{{Regex: private}},
		MutationTrace: &model.MutationTrace{RequestIDs: []string{private}},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := artifactio.Write(context.Background(), dir, "report/proof.json", data); err != nil {
		t.Fatal(err)
	}
	campaign := model.Campaign{ID: campaignID, Status: model.CampaignFinished, Config: model.CampaignConfig{
		Target:  model.TargetURL{BaseURL: "https://target.test"},
		Limits:  model.CampaignLimits{Workers: 1, RPS: 1, ReqTimeoutMs: 1000, MaxTests: 1},
		Anomaly: anomaly,
		Mutations: model.MutationConfig{
			XMLBody: true, XMLXXEURI: "https://callback.test/?id=" + privateCallback,
			HeaderDictionary: map[string][]string{"X-Trace": {private}},
		},
	}}
	if err := operations.ValidateCampaignConfig(&campaign.Config); err != nil {
		t.Fatal("redaction fixture uses an invalid campaign", err)
	}
	snapshot := model.CampaignReportSnapshot{AsOf: time.Now().UTC(), Campaign: model.CampaignReportInfo{ID: campaignID, Status: campaign.Status}, Findings: []model.CampaignReportFinding{{ID: findingID, Type: string(finding.Type), Status: string(finding.Status), Severity: "INFO", Endpoint: "/reset/" + private, ArtifactID: artifactID, EvidenceState: "READY"}}}
	snapshot.Findings[0].RunID = finding.RunID
	// Older durable receipts are re-sanitized when read through the protocol.
	ledger := operations.NewMemoryLedger()
	operationID := uuid.NewString()
	result, err := json.Marshal(map[string]any{"finding": finding, "artifact": payload, "config": campaign.Config})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.Claim(context.Background(), operations.Operation{ID: operationID, Status: "COMPLETED", Result: result}); err != nil {
		t.Fatal(err)
	}
	service := operations.NewEphemeral(operations.Config{
		Ledger:   ledger,
		Findings: &findingsFake{finding: finding}, Recordings: &recordingsFake{rows: map[string]model.RecordingSession{recordingID: recording}},
		Campaigns: &campaignsFake{rows: map[string]model.Campaign{campaignID: campaign}}, Reports: mcpReportStore{snapshot: snapshot},
		Artifacts: redactionArtifactStore{receipt: model.Artifact{ID: artifactID, FindingID: findingID, State: "READY", FilePath: "report/proof.json", SizeBytes: int64(len(data)), SHA256: artifactio.Digest(data)}}, ArtifactDir: dir,
	})
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	return New(service), findingID, campaignID, recordingID, operationID
}

// Tools, resources and prompts must enforce the same policy on both transports.
func TestMCPRedactionAcrossAllEvidencePaths(t *testing.T) {
	for _, transport := range []string{"memory", "http"} {
		t.Run(transport, func(t *testing.T) {
			s, findingID, campaignID, recordingID, operationID := redactionFixture(t)
			var conn *sdk.ClientSession
			if transport == "memory" {
				conn = client(t, s)
			} else {
				token := strings.Repeat("redaction-token-", 3)
				server := httptest.NewServer(s.HTTP(token, nil))
				t.Cleanup(server.Close)
				var err error
				conn, err = sdk.NewClient(&sdk.Implementation{Name: "redaction-test", Version: "1"}, nil).Connect(context.Background(), &sdk.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: authTransport{base: http.DefaultTransport, token: token}}}, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = conn.Close() })
			}
			assertSafe := func(t *testing.T, value any) {
				t.Helper()
				data, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				for _, marker := range []string{privateTraffic, privatePointer, privateCallback} {
					if bytes.Contains(data, []byte(marker)) || bytes.Contains(data, []byte(base64.StdEncoding.EncodeToString([]byte(marker)))) {
						t.Fatal("private value escaped the protocol boundary", marker)
					}
				}
			}
			for name, args := range map[string]any{
				"list_findings": operations.FindingFilter{Limit: 1}, "get_finding_detail": FindingInput{FindingID: findingID},
				"get_campaign_status": CampaignInput{CampaignID: campaignID}, "get_operation_status": OperationInput{OperationID: operationID},
				"watch_progress": operations.ProgressInput{Kind: "reproduction", ID: findingID, WaitSeconds: 1},
			} {
				t.Run(name, func(t *testing.T) {
					data := output(t, call(t, conn, name, args))
					assertSafe(t, data)
					if name == "get_finding_detail" && !bytes.Contains(mustJSON(t, data), []byte(`"matched_runs":3`)) {
						t.Fatal("controlled proof metadata disappeared")
					}
				})
			}
			for kind, id := range map[string]string{"findings": findingID, "artifacts": findingID, "recordings": recordingID, "campaigns": campaignID, "operations": operationID, "stats": campaignID} {
				t.Run("resource_"+kind, func(t *testing.T) {
					result, err := conn.ReadResource(context.Background(), &sdk.ReadResourceParams{URI: "ffuuzz://" + kind + "/" + id})
					if err != nil || len(result.Contents) != 1 {
						t.Fatal("resource unavailable", err)
					}
					assertSafe(t, result)
					if kind == "campaigns" && (!strings.Contains(result.Contents[0].Text, `"detect_diff":true`) || !strings.Contains(result.Contents[0].Text, `"xml_body":true`)) {
						t.Fatal("public campaign settings disappeared")
					}
				})
			}
			for _, name := range []string{"analyze_finding", "triage_guidance", "report_generation"} {
				t.Run("prompt_"+name, func(t *testing.T) {
					arguments := map[string]string{"finding_id": findingID}
					if name == "report_generation" {
						arguments = map[string]string{"campaign_id": campaignID}
					}
					result, err := conn.GetPrompt(context.Background(), &sdk.GetPromptParams{Name: name, Arguments: arguments})
					if err != nil || len(result.Messages) != 1 {
						t.Fatal("prompt unavailable", err)
					}
					assertSafe(t, result)
				})
			}
			for _, format := range []string{"json", "csv", "html", "markdown"} {
				t.Run("export_"+format, func(t *testing.T) {
					data := output(t, call(t, conn, "export_findings", operations.ExportInput{Filter: operations.FindingFilter{Limit: 1}, Format: format}))
					assertSafe(t, data)
					if data["content"] == "" {
						t.Fatal("empty export")
					}
				})
			}
			for _, format := range []string{"json", "csv", "html", "markdown", "pdf"} {
				t.Run("campaign_report_"+format, func(t *testing.T) {
					data := output(t, call(t, conn, "export_campaign_report", operations.CampaignReportInput{CampaignID: campaignID, Options: findingreport.CampaignOptions{Format: format, ArtifactMode: "redacted"}}))
					assertSafe(t, data)
					var out findingreport.Export
					if err := json.Unmarshal(mustJSON(t, data), &out); err != nil {
						t.Fatal(err)
					}
					content, err := out.ContentBytes()
					if err != nil || len(content) == 0 || !out.Redacted {
						t.Fatal("invalid redacted report", err)
					}
					assertSafe(t, string(content))
					// Extracted PDF text is verified separately in opt-in acceptance.
					if output := os.Getenv("FFUUZZ_REDACTION_TEST_OUTPUT_DIR"); format == "pdf" && output != "" {
						if !filepath.IsAbs(output) {
							t.Fatal("absolute PDF acceptance directory required")
						}
						if err := os.WriteFile(filepath.Join(output, "redacted-mcp-"+transport+".pdf"), content, 0600); err != nil {
							t.Fatal(err)
						}
					}
				})
			}
		})
	}
}
