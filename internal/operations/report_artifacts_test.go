package operations

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
)

type reportArtifactStoreFunc func(context.Context, string) (*model.Artifact, error)

func (f reportArtifactStoreFunc) GetByFindingID(ctx context.Context, id string) (*model.Artifact, error) {
	return f(ctx, id)
}

func TestDetailedReportVerifiesEvidenceRedactsAndRestrictsRaw(t *testing.T) {
	ctx := context.Background()
	snapshot := operationReportSnapshot()
	f := snapshot.Findings[0]
	dir := t.TempDir()
	payload := model.ArtifactPayload{FindingID: f.ID, CampaignID: snapshot.Campaign.ID, Target: model.TargetURL{BaseURL: "https://user:PRIVATE_PASSWORD@target.test?key=PRIVATE_QUERY"}, Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "POST", Path: "/replay", Query: "token=PRIVATE_QUERY", Headers: map[string][]string{"Authorization": {"Bearer PRIVATE_AUTH"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte("PRIVATE_BODY"))}}}}}
	payload.Session.Entries[0].Request.SchemaHints = []model.ParameterHint{{SerializedValue: "PRIVATE_HINT", Enum: []string{"PRIVATE_ENUM"}}}
	payload.FailureCriterion.ServerErrorEvidence = &model.ServerErrorEvidence{Samples: []model.ServerErrorSample{{ResponseSnippetB64: base64.StdEncoding.EncodeToString([]byte("PRIVATE_SAMPLE"))}}}
	// Derived finding fields must obey the same policy as private HTTP bytes.
	payload.FailureCriterion.FormalDetails = &model.FindingDetails{HTTPStatus: 200, ReflectionContext: "PRIVATE_CONTEXT", ReflectedInput: "PRIVATE_INPUT", BaselineHeaderValue: "PRIVATE_OLD_HEADER", ObservedHeaderValue: "PRIVATE_NEW_HEADER", NewJSONKeys: []string{"PRIVATE_DYNAMIC_KEY"}}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	receipt := model.Artifact{ID: f.ArtifactID, FindingID: f.ID, State: "READY", FilePath: "report/proof.json", SizeBytes: int64(len(data)), SHA256: artifactio.Digest(data)}
	if err := artifactio.Write(ctx, dir, receipt.FilePath, data); err != nil {
		t.Fatal(err)
	}
	s := NewEphemeral(Config{Reports: reportStoreFunc(func(context.Context, string) (*model.CampaignReportSnapshot, error) { return &snapshot, nil }), Artifacts: reportArtifactStoreFunc(func(context.Context, string) (*model.Artifact, error) { copy := receipt; return &copy, nil }), ArtifactDir: dir})
	t.Cleanup(func() { _ = s.Close(ctx) })
	in := CampaignReportInput{CampaignID: snapshot.Campaign.ID, Options: findingreport.CampaignOptions{Format: "json", ArtifactMode: "redacted"}}
	result, err := s.CampaignReport(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Redacted || strings.Contains(result.Content, "PRIVATE_") || strings.Contains(result.Content, base64.StdEncoding.EncodeToString([]byte("PRIVATE_SAMPLE"))) || strings.Contains(result.Content, payload.Session.Entries[0].Request.BodyB64) || !strings.Contains(result.Content, `"file_verified": true`) || !strings.Contains(result.Content, `"order": 1`) {
		t.Fatal("redaction or verified replay steps missing", result.Content)
	}
	// Check the structured input before binary/PDF rendering can encode its text.
	var document findingreport.CampaignDocument
	if err := json.Unmarshal([]byte(result.Content), &document); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"csv", "html", "markdown", "pdf"} {
		in.Options.Format = format
		out, err := s.CampaignReport(ctx, in)
		if err != nil || !out.Redacted || strings.Contains(out.Content, "PRIVATE_") {
			t.Fatal("redacted report failed", format, err)
		}
		if _, err := out.ContentBytes(); err != nil {
			t.Fatal(err)
		}
	}
	in.Options.ArtifactMode = "raw"
	if _, err := s.CampaignReport(ctx, in); PublicError(err).Code != "RAW_REPORT_UNAVAILABLE" {
		t.Fatal("model-facing operation allowed raw bytes", err)
	}
	in.AllowRawArtifacts = true
	for _, format := range []string{"json", "html", "markdown", "csv", "pdf"} {
		in.Options.Format = format
		out, err := s.CampaignReport(ctx, in)
		if err != nil || out == nil || out.Redacted {
			t.Fatal("raw report failed", format, err)
		}
		if _, err := out.ContentBytes(); err != nil {
			t.Fatal(err)
		}
		if format != "pdf" && !strings.Contains(out.Content, "PRIVATE_AUTH") {
			t.Fatal("raw session omitted", format)
		}
	}
	// A changed file must not be exported just because the database says READY.
	if err := os.WriteFile(filepath.Join(dir, receipt.FilePath), []byte(`{"changed":"PRIVATE_TAMPER"}`), 0600); err != nil {
		t.Fatal(err)
	}
	in.Options.Format = "json"
	out, err := s.CampaignReport(ctx, in)
	if err != nil || strings.Contains(out.Content, "PRIVATE_TAMPER") || strings.Contains(out.Content, `"file_verified": true`) || !strings.Contains(out.Content, `"state": "UNAVAILABLE"`) {
		t.Fatal("tampered content exported", err)
	}
	// A fresh receipt is not silently substituted into the older report snapshot.
	receipt.ID = snapshot.Campaign.ID
	out, err = s.CampaignReport(ctx, in)
	if err != nil || !strings.Contains(out.Content, "RECEIPT_CHANGED") {
		t.Fatal("changed receipt not labelled", err)
	}
}

func TestDetailedReportLimitsAndIdentityBindings(t *testing.T) {
	ctx := context.Background()
	snapshot := operationReportSnapshot()
	f := snapshot.Findings[0]
	dir := t.TempDir()
	data := []byte(`{"finding_id":"wrong","campaign_id":"wrong","session":{}}`)
	if err := artifactio.Write(ctx, dir, "report/proof.json", data); err != nil {
		t.Fatal(err)
	}
	receipt := model.Artifact{ID: f.ArtifactID, FindingID: f.ID, State: "READY", FilePath: "report/proof.json", SizeBytes: int64(len(data)), SHA256: artifactio.Digest(data)}
	s := NewEphemeral(Config{ArtifactDir: dir, Artifacts: reportArtifactStoreFunc(func(context.Context, string) (*model.Artifact, error) { return &receipt, nil })})
	t.Cleanup(func() { _ = s.Close(ctx) })
	options := findingreport.CampaignOptions{ArtifactMode: "redacted", Sections: []string{"evidence"}}
	if err := s.attachReportArtifacts(ctx, &snapshot, options); err != nil || snapshot.Findings[0].Artifact.Verified || snapshot.Findings[0].Artifact.State != "IDENTITY_MISMATCH" {
		t.Fatal("wrong evidence identity accepted", err)
	}
	receipt.SizeBytes = maxReportArtifactBytes + 1
	if err := s.attachReportArtifacts(ctx, &snapshot, options); err != model.ErrReportLimit {
		t.Fatal("artifact byte budget ignored", err)
	}
	snapshot.Findings = make([]model.CampaignReportFinding, 101)
	if err := s.attachReportArtifacts(ctx, &snapshot, options); err != model.ErrReportLimit {
		t.Fatal("artifact count budget ignored", err)
	}
}
