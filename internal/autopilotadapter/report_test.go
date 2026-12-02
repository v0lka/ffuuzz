package autopilotadapter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type reportFixtureRuns struct {
	run          *model.CampaignRun
	campaign, id string
	calls        int
	err          error
}

type reportFixtureHistory struct {
	*reportFixtureFindings
	refs  []string
	calls int
}

func (h *reportFixtureHistory) ReportRunFindingRefs(_ context.Context, campaign, run string, limit, offset int) ([]string, error) {
	h.calls++
	if campaign != h.campaign || run != h.run || limit != h.limit || offset != h.offset {
		return nil, contract.ErrPermission
	}
	return h.refs, h.err
}

func TestReportCaptureProjectionRetainsDeletedHistoricalMembership(t *testing.T) {
	findings, evidence, finding := reportProjectionFixture(t)
	deleted := uuid.NewString()
	history := &reportFixtureHistory{reportFixtureFindings: findings, refs: []string{finding, deleted}}
	ports, err := NewReportCapturePorts(&reportFixtureRuns{}, history, evidence)
	if err != nil {
		t.Fatal(err)
	}
	refs, err := ports.Findings(context.Background(), findings.campaign, findings.run, 65, 0)
	if err != nil || !reflect.DeepEqual(refs, history.refs) || history.calls != 1 || findings.calls.Load() != 0 {
		t.Fatal("historical reader was bypassed", refs, err)
	}
	refs[0] = uuid.NewString()
	if history.refs[0] != finding {
		t.Fatal("mutable historical membership escaped")
	}
	projection, err := ports.Finding(context.Background(), uuid.NewString(), findings.campaign, deleted, []string{findings.run})
	if err != nil || projection.FindingRef != deleted || !reflect.DeepEqual(projection.RunRefs, []string{findings.run}) || projection.EvidenceState != "unavailable" {
		t.Fatal("deleted finding lost its run membership", projection, err)
	}
}

func TestReportCaptureProjectionPreservesReadErrorsOnEveryPort(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err, want error
	}{
		{"cancelled", fmt.Errorf("read: %w", context.Canceled), context.Canceled},
		{"deadline", fmt.Errorf("read: %w", context.DeadlineExceeded), context.DeadlineExceeded},
		{"missing", operations.Fail("NOT_FOUND", "missing", operations.KindNotFound), contract.ErrNotFound},
		{"unavailable", errors.New("PRIVATE_READ_FAILURE"), contract.ErrRoleUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			findings, evidence, finding := reportProjectionFixture(t)
			runs := &reportFixtureRuns{campaign: findings.campaign, id: findings.run, err: tc.err}
			findings.err = tc.err
			evidence.read = func(context.Context, string) (*operations.FindingEvidenceSource, error) { return nil, tc.err }
			ports, err := NewReportCapturePorts(runs, findings, evidence)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = ports.Run(context.Background(), findings.campaign, findings.run); !errors.Is(err, tc.want) {
				t.Fatal(err, tc.want)
			}
			if _, err = ports.Findings(context.Background(), findings.campaign, findings.run, 65, 0); !errors.Is(err, tc.want) {
				t.Fatal(err, tc.want)
			}
			history := &reportFixtureHistory{reportFixtureFindings: findings}
			historical, _ := NewReportCapturePorts(runs, history, evidence)
			if _, err = historical.Findings(context.Background(), findings.campaign, findings.run, 65, 0); !errors.Is(err, tc.want) {
				t.Fatal("historical read error", err, tc.want)
			}
			got, err := ports.Finding(context.Background(), uuid.NewString(), findings.campaign, finding, []string{findings.run})
			if tc.name == "missing" {
				if err != nil || got.EvidenceState != "unavailable" {
					t.Fatal(got, err)
				}
			} else if !errors.Is(err, tc.want) {
				t.Fatal(err, tc.want)
			}
		})
	}
}

func (r *reportFixtureRuns) GetRun(_ context.Context, campaign, id string) (*model.CampaignRun, error) {
	r.calls++
	if campaign != r.campaign || id != r.id {
		return nil, contract.ErrPermission
	}
	return r.run, r.err
}

type reportFixtureFindings struct {
	refs          []string
	campaign, run string
	limit, offset int
	calls         atomic.Int32
	err           error
}

func (f *reportFixtureFindings) RunFindingRefs(_ context.Context, campaign, run string, limit, offset int) ([]string, error) {
	f.calls.Add(1)
	if campaign != f.campaign || run != f.run || limit != f.limit || offset != f.offset {
		return nil, contract.ErrPermission
	}
	return f.refs, f.err
}

func TestReportCaptureProjectionSelectsExactRunAndDistinctCounters(t *testing.T) {
	sourceFindings, evidence, finding := reportProjectionFixture(t)
	campaign, run := sourceFindings.campaign, sourceFindings.run
	runs := &reportFixtureRuns{campaign: campaign, id: run, run: &model.CampaignRun{ID: run, CampaignID: campaign, Status: model.CampaignFinished, TestsDone: 21, FindingsN: 17, ObservedFindings: 1, CompletionReason: "PRIVATE_REASON", RecordingIDs: []string{"PRIVATE_RECORDING"}, Config: model.CampaignConfig{}, Execution: model.ExecutionStats{Available: true, RequestsSent: 63}}}
	findings := &reportFixtureFindings{campaign: campaign, run: run, refs: []string{finding}, limit: 37, offset: 41}
	ports, err := NewReportCapturePorts(runs, findings, evidence)
	if err != nil {
		t.Fatal(err)
	}
	projection, err := ports.Run(context.Background(), campaign, run)
	if err != nil || projection.CampaignRef != campaign || projection.RunRef != run || projection.Status != "FINISHED" || !projection.StatisticsAvailable || projection.TestsTotal != 21 || projection.RawFindings != 17 || runs.calls != 1 {
		t.Fatal(projection, err, runs.calls)
	}
	if data := reportJSON(t, projection); strings.Contains(string(data), "PRIVATE") || strings.Contains(string(data), "requests_sent") {
		t.Fatal("private run or unrelated traffic data escaped", string(data))
	}
	refs, err := ports.Findings(context.Background(), campaign, run, 37, 41)
	if err != nil || !reflect.DeepEqual(refs, []string{finding}) || findings.calls.Load() != 1 {
		t.Fatal(refs, err, findings.calls.Load())
	}
	refs[0] = uuid.NewString()
	if findings.refs[0] != finding {
		t.Fatal("adapter returned mutable reader storage")
	}
	if _, err := ports.Run(context.Background(), campaign, uuid.NewString()); !errors.Is(err, contract.ErrRoleUnavailable) {
		t.Fatal("exact selected run was substituted", err)
	}
}

func TestReportCaptureProjectionRetainsBoundedRedactedEvidenceAndMembership(t *testing.T) {
	findings, evidence, finding := reportProjectionFixture(t)
	runs := &reportFixtureRuns{}
	ports, err := NewReportCapturePorts(runs, findings, evidence)
	if err != nil {
		t.Fatal(err)
	}
	sourceID := uuid.NewString()
	membership := []string{findings.run, uuid.NewString()}
	before := reportJSON(t, evidence.sources[finding])
	projection, err := ports.Finding(context.Background(), sourceID, findings.campaign, finding, membership)
	if err != nil || projection.FindingRef != finding || !reflect.DeepEqual(projection.RunRefs, membership) || projection.Type != string(model.FindingServerError) || projection.Status != "CONFIRMED" || projection.Severity != string(model.SeverityMedium) || projection.EvidenceState != "ready" || !canonicalID(projection.EvidenceRef) || len(projection.Evidence) > findingEvidencePayloadBytes {
		t.Fatal(projection, err)
	}
	if data := reportJSON(t, projection); strings.Contains(string(data), "PRIVATE") || strings.Contains(string(data), "https://") || strings.Contains(string(data), "file_path") || strings.Contains(string(data), "artifact_sha256") {
		t.Fatal("private source escaped", string(data))
	}
	if !reflect.DeepEqual(before, reportJSON(t, evidence.sources[finding])) {
		t.Fatal("projection modified capture input")
	}
	proof := append(json.RawMessage{}, projection.Evidence...)
	membership[0] = uuid.NewString()
	evidence.sources[finding].Evidence.Samples = nil
	if projection.RunRefs[0] != findings.run || !reflect.DeepEqual(projection.Evidence, proof) {
		t.Fatal("projection retained mutable evidence or run slices")
	}
	other, err := ports.Finding(context.Background(), uuid.NewString(), findings.campaign, finding, []string{findings.run})
	if err != nil || other.EvidenceRef == projection.EvidenceRef {
		t.Fatal("evidence identity escaped its source snapshot", other, err)
	}
}

func TestReportCaptureProjectionMissingAndUnknownFindingRemainVisible(t *testing.T) {
	for _, scenario := range []string{"missing", "unknown_fields", "oversized_evidence"} {
		t.Run(scenario, func(t *testing.T) {
			findings, evidence, finding := reportProjectionFixture(t)
			source := evidence.sources[finding]
			switch scenario {
			case "missing":
				evidence.sources = nil
			case "unknown_fields":
				source.Finding.Type = "PRIVATE_TYPE"
				source.Finding.Status = "PRIVATE_STATUS"
				source.Finding.Severity = "PRIVATE_SEVERITY"
			case "oversized_evidence":
				source.Evidence.Samples = make([]model.EvidenceSample, 3000)
			}
			ports, err := NewReportCapturePorts(&reportFixtureRuns{}, findings, evidence)
			if err != nil {
				t.Fatal(err)
			}
			got, err := ports.Finding(context.Background(), uuid.NewString(), findings.campaign, finding, []string{findings.run})
			if err != nil || got.FindingRef != finding || !reflect.DeepEqual(got.RunRefs, []string{findings.run}) || !canonicalID(got.EvidenceRef) || len(got.Evidence) > findingEvidencePayloadBytes || strings.Contains(string(reportJSON(t, got)), "PRIVATE") {
				t.Fatal(got, err)
			}
			if scenario == "missing" && (got.EvidenceState != "unavailable" || got.Type != "unknown" || got.Status != "unknown" || got.Severity != "unknown") {
				t.Fatal("missing source omitted membership or became a clean finding", got)
			}
			if scenario == "unknown_fields" && (got.Type != "unknown" || got.Status != "unknown" || got.Severity != "unknown") {
				t.Fatal("unknown free form metadata was accepted", got)
			}
			if scenario == "oversized_evidence" && got.EvidenceState != "insufficient_evidence" {
				t.Fatal("oversized evidence remained ready", got)
			}
		})
	}
}

func TestReportCaptureProjectionRejectsIdentityMismatchAndPreservesCancellation(t *testing.T) {
	for _, scenario := range []string{"missing_run", "wrong_run", "wrong_campaign", "negative_tests", "negative_findings", "unknown_run_status", "finding_campaign", "finding_identity", "nil_finding", "cancelled_read"} {
		t.Run(scenario, func(t *testing.T) {
			findings, evidence, finding := reportProjectionFixture(t)
			runs := &reportFixtureRuns{campaign: findings.campaign, id: findings.run, run: &model.CampaignRun{ID: findings.run, CampaignID: findings.campaign, Status: model.CampaignFinished}}
			switch scenario {
			case "missing_run":
				runs.run = nil
			case "wrong_run":
				runs.run.ID = uuid.NewString()
			case "wrong_campaign":
				runs.run.CampaignID = uuid.NewString()
			case "negative_tests":
				runs.run.TestsDone = -1
			case "negative_findings":
				runs.run.FindingsN = -1
			case "unknown_run_status":
				runs.run.Status = "PRIVATE_STATUS"
			case "finding_campaign":
				evidence.sources[finding].Finding.CampaignID = uuid.NewString()
			case "finding_identity":
				evidence.sources[finding].Finding.ID = uuid.NewString()
			case "nil_finding":
				evidence.read = func(context.Context, string) (*operations.FindingEvidenceSource, error) { return nil, nil }
			case "cancelled_read":
				evidence.read = func(context.Context, string) (*operations.FindingEvidenceSource, error) { return nil, context.Canceled }
			}
			ports, _ := NewReportCapturePorts(runs, findings, evidence)
			if strings.HasPrefix(scenario, "finding_") || scenario == "nil_finding" || scenario == "cancelled_read" {
				_, err := ports.Finding(context.Background(), uuid.NewString(), findings.campaign, finding, []string{findings.run})
				want := contract.ErrConflict
				if scenario == "cancelled_read" {
					want = context.Canceled
				}
				if !errors.Is(err, want) {
					t.Fatal(err, want)
				}
				return
			}
			got, err := ports.Run(context.Background(), findings.campaign, findings.run)
			if scenario == "unknown_run_status" {
				if err != nil || got.Status != "unknown" {
					t.Fatal(got, err)
				}
				return
			}
			want := contract.ErrConflict
			if scenario == "missing_run" {
				want = contract.ErrNotFound
			}
			if !errors.Is(err, want) {
				t.Fatal(got, err, want)
			}
		})
	}
}

func TestReportCaptureProjectionRejectsMalformedAuthorityBeforeReads(t *testing.T) {
	findings, evidence, finding := reportProjectionFixture(t)
	runs := &reportFixtureRuns{campaign: findings.campaign, id: findings.run}
	ports, _ := NewReportCapturePorts(runs, findings, evidence)
	for _, source := range []string{"", "PRIVATE_SOURCE", strings.ToUpper(uuid.NewString())} {
		if _, err := ports.Finding(context.Background(), source, findings.campaign, finding, []string{findings.run}); !errors.Is(err, contract.ErrInvalid) {
			t.Fatal(err)
		}
	}
	for _, memberships := range [][]string{nil, {"PRIVATE_RUN"}, {findings.run, findings.run}} {
		if _, err := ports.Finding(context.Background(), uuid.NewString(), findings.campaign, finding, memberships); !errors.Is(err, contract.ErrInvalid) {
			t.Fatal(err)
		}
	}
	if _, err := ports.Run(context.Background(), "PRIVATE_CAMPAIGN", findings.run); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal(err)
	}
	for _, page := range [][2]int{{0, 0}, {contract.MaxReportFindings + 2, 0}, {1, -1}, {1, contract.MaxReportFindings + 1}} {
		if _, err := ports.Findings(context.Background(), findings.campaign, findings.run, page[0], page[1]); !errors.Is(err, contract.ErrInvalid) {
			t.Fatal(err)
		}
	}
	if evidence.calls.Load() != 0 || findings.calls.Load() != 0 || runs.calls != 0 {
		t.Fatal("malformed authority reached a source reader")
	}
	if _, err := NewReportCapturePorts(nil, findings, evidence); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal(err)
	}
}

type reportFixtureEvidence struct {
	sources map[string]*operations.FindingEvidenceSource
	calls   atomic.Int32
	read    func(context.Context, string) (*operations.FindingEvidenceSource, error)
}

func (r *reportFixtureEvidence) CaptureFindingEvidence(ctx context.Context, id string, limit int64) (*operations.FindingEvidenceSource, error) {
	r.calls.Add(1)
	if limit != 4<<20 {
		return nil, contract.ErrInvalid
	}
	if r.read != nil {
		return r.read(ctx, id)
	}
	if source := r.sources[id]; source != nil {
		return source, nil
	}
	return nil, operations.Fail("NOT_FOUND", "finding missing", operations.KindNotFound)
}
func reportJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func reportProjectionFixture(t *testing.T) (*reportFixtureFindings, *reportFixtureEvidence, string) {
	t.Helper()
	campaign, run, finding, artifact, historicalRun := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	raw := []byte("PRIVATE_ARTIFACT_BYTES")
	digest := sha256.Sum256(raw)
	source := &operations.FindingEvidenceSource{
		Finding:           model.Finding{ID: finding, CampaignID: campaign, RunID: historicalRun, ArtifactID: artifact, Type: model.FindingServerError, Status: model.FindingConfirmed, Severity: model.SeverityMedium, Endpoint: "/PRIVATE_ENDPOINT", MutationPayload: "PRIVATE_MUTATION", ReproduceStatus: "CONFIRMED", ReproduceResult: &model.ReproductionResult{Verdict: "confirmed"}},
		Artifact:          &model.Artifact{ID: artifact, FindingID: finding, State: "READY", SHA256: hex.EncodeToString(digest[:]), SizeBytes: int64(len(raw)), FilePath: "PRIVATE_DIRECTORY/evidence.json"},
		ArtifactSizeBytes: int64(len(raw)), ArtifactRunID: historicalRun, State: "ready",
		Evidence: &model.FindingEvidence{SchemaVersion: 3, FindingID: finding, CampaignID: campaign, ArtifactID: artifact, FindingType: model.FindingServerError, State: "ready", Limitations: []string{}, Samples: []model.EvidenceSample{{Source: "artifact", Status: 500, Outcome: "server_error"}}},
	}
	return &reportFixtureFindings{campaign: campaign, run: run, refs: []string{finding}, limit: 65}, &reportFixtureEvidence{sources: map[string]*operations.FindingEvidenceSource{finding: source}}, finding
}
