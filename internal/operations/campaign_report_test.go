package operations

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// Store callbacks exercise cancellation and shutdown without initiating target traffic.
type reportStoreFunc func(context.Context, string) (*model.CampaignReportSnapshot, error)

func (fn reportStoreFunc) CampaignReportSnapshot(ctx context.Context, id string) (*model.CampaignReportSnapshot, error) {
	return fn(ctx, id)
}
func operationReportSnapshot() model.CampaignReportSnapshot {
	return model.CampaignReportSnapshot{AsOf: time.Now().UTC(), Campaign: model.CampaignReportInfo{ID: uuid.NewString(), Name: "campaign", Status: model.CampaignFinished}, Findings: []model.CampaignReportFinding{{ID: uuid.NewString(), Endpoint: "https://USER:PRIVATE_PASSWORD@example.test/path?token=PRIVATE_QUERY#PRIVATE_FRAGMENT", Type: "SERVER_ERROR", Status: "CONFIRMED", Severity: "HIGH", EvidenceState: "READY", ArtifactID: uuid.NewString(), ReproduceStatus: "CONFIRMED", ReproduceRuns: 3, Reproducibility: 1}}}
}

func TestCampaignReportSharedValidationAndRedaction(t *testing.T) {
	snapshot := operationReportSnapshot()
	var calls atomic.Int32
	s := NewEphemeral(Config{Reports: reportStoreFunc(func(context.Context, string) (*model.CampaignReportSnapshot, error) {
		calls.Add(1)
		return &snapshot, nil
	})})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	for _, in := range []CampaignReportInput{{CampaignID: "bad"}, {CampaignID: snapshot.Campaign.ID, Options: findingreport.CampaignOptions{Format: "rtf"}}, {CampaignID: snapshot.Campaign.ID, Options: findingreport.CampaignOptions{Sections: []string{"config"}}}} {
		if _, err := s.CampaignReport(context.Background(), in); err == nil {
			t.Fatal("invalid arguments reached report generation")
		}
	}
	if calls.Load() != 0 {
		t.Fatal("validation happened after storage access")
	}
	for _, format := range []string{"json", "html", "markdown", "csv"} {
		out, err := s.CampaignReport(context.Background(), CampaignReportInput{CampaignID: strings.ToUpper(snapshot.Campaign.ID), Options: findingreport.CampaignOptions{Format: format}})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.Content, "PRIVATE_") || strings.Contains(out.Content, "USER:") || !strings.Contains(out.Content, "example.test/path") {
			t.Fatalf("%s leaks URL secrets or loses endpoint", format)
		}
	}
	if !strings.Contains(snapshot.Findings[0].Endpoint, "PRIVATE_PASSWORD") {
		t.Fatal("report modified the stored snapshot")
	}
}

func TestCampaignReportErrorsLimitsAndMalformedMetadata(t *testing.T) {
	snapshot := operationReportSnapshot()
	for _, tc := range []struct {
		name  string
		store CampaignReportStore
		code  string
	}{
		{"unavailable", nil, "REPORT_UNAVAILABLE"},
		{"missing", reportStoreFunc(func(context.Context, string) (*model.CampaignReportSnapshot, error) { return nil, nil }), "NOT_FOUND"},
		{"database", reportStoreFunc(func(context.Context, string) (*model.CampaignReportSnapshot, error) {
			return nil, errors.New("postgres PRIVATE_DB_PATH")
		}), "OPERATION_FAILED"},
		{"budget", reportStoreFunc(func(context.Context, string) (*model.CampaignReportSnapshot, error) { return nil, model.ErrReportLimit }), "REPORT_TOO_LARGE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewEphemeral(Config{Reports: tc.store})
			defer func() { _ = s.Close(context.Background()) }()
			_, err := s.CampaignReport(context.Background(), CampaignReportInput{CampaignID: snapshot.Campaign.ID})
			public := PublicError(err)
			if err == nil || public.Code != tc.code || strings.Contains(public.Message, "PRIVATE_") {
				t.Fatalf("bad public error: %+v", public)
			}
		})
	}
	snapshot.Findings[0].Severity = "PRIVATE_ENUM_SECRET"
	snapshot.Findings[0].Reproducibility = math.NaN()
	snapshot.Findings[0].ReproduceRuns = -1
	snapshot.Findings[0].Endpoint = "https://" + strings.Repeat("PASSWORD", 1000) + "@example.test/path?private=PRIVATE_VALUE"
	safe, err := safeReportSnapshot(context.Background(), snapshot, snapshot.Campaign.ID)
	if err != nil || safe.Findings[0].Severity != "UNKNOWN" || safe.Findings[0].Reproducibility != 0 || !safe.Findings[0].MetadataTruncated || safe.Findings[0].Endpoint != "https://example.test/path" {
		t.Fatalf("malformed metadata: %+v %v", safe, err)
	}
	snapshot.Findings = append(snapshot.Findings, snapshot.Findings[0])
	if _, err := safeReportSnapshot(context.Background(), snapshot, snapshot.Campaign.ID); err == nil {
		t.Fatal("duplicate findings silently counted twice")
	}
	snapshot.Findings = make([]model.CampaignReportFinding, model.MaxReportFindings+1)
	if _, err := safeReportSnapshot(context.Background(), snapshot, snapshot.Campaign.ID); !errors.Is(err, model.ErrReportLimit) {
		t.Fatal("oversized snapshot accepted")
	}
}

func TestCampaignReportConcurrencyCancellationAndClose(t *testing.T) {
	entered := make(chan struct{}, 2)
	returned := make(chan error, 2)
	snapshot := operationReportSnapshot()
	s := NewEphemeral(Config{Reports: reportStoreFunc(func(ctx context.Context, _ string) (*model.CampaignReportSnapshot, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	})})
	caller, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, ctx := range []context.Context{caller, context.Background()} {
		go func() {
			_, err := s.CampaignReport(ctx, CampaignReportInput{CampaignID: snapshot.Campaign.ID})
			returned <- err
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("report did not reach storage")
		}
	}
	if _, err := s.CampaignReport(context.Background(), CampaignReportInput{CampaignID: snapshot.Campaign.ID}); PublicError(err).Code != "REPORT_BUSY" {
		t.Fatal("concurrent report budget ignored")
	}
	cancel()
	if err := <-returned; !errors.Is(err, context.Canceled) {
		t.Fatal("caller cancellation not propagated")
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer closeCancel()
	if err := s.Close(closeCtx); err != nil {
		t.Fatal(err)
	}
	if err := <-returned; !errors.Is(err, context.Canceled) {
		t.Fatal("shutdown did not cancel and wait for report")
	}
	if _, err := s.CampaignReport(context.Background(), CampaignReportInput{CampaignID: snapshot.Campaign.ID}); PublicError(err).Code != "SHUTTING_DOWN" {
		t.Fatal("report accepted during shutdown")
	}
}

func TestCampaignReportEvidenceSelectionDoesNotLeakOtherSections(t *testing.T) {
	snapshot := operationReportSnapshot()
	s := NewEphemeral(Config{Reports: reportStoreFunc(func(context.Context, string) (*model.CampaignReportSnapshot, error) { return &snapshot, nil })})
	defer func() { _ = s.Close(context.Background()) }()
	out, err := s.CampaignReport(context.Background(), CampaignReportInput{CampaignID: snapshot.Campaign.ID, Options: findingreport.CampaignOptions{Format: "json", Sections: []string{"evidence"}}})
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(out.Content), &data); err != nil {
		t.Fatal(err)
	}
	if data["findings"] != nil || data["reproduction"] != nil || data["summary"] != nil || strings.Contains(out.Content, "example.test") {
		t.Fatal("disabled sections remain in exported content")
	}
}

func TestCampaignReportPreservesInconclusiveReproduction(t *testing.T) {
	snapshot := operationReportSnapshot()
	snapshot.Findings[0].ReproduceStatus = string(model.ReproduceInconclusive)
	s := NewEphemeral(Config{Reports: reportStoreFunc(func(context.Context, string) (*model.CampaignReportSnapshot, error) {
		return &snapshot, nil
	})})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	for _, format := range []string{"json", "html", "markdown", "csv"} {
		out, err := s.CampaignReport(context.Background(), CampaignReportInput{CampaignID: snapshot.Campaign.ID, Options: findingreport.CampaignOptions{Format: format}})
		if err != nil || out == nil || !strings.Contains(out.Content, "INCONCLUSIVE") || strings.Contains(out.Content, "UNKNOWN") {
			t.Fatalf("%s lost the inconclusive reproduction status: %v", format, err)
		}
		if format == "json" {
			var document findingreport.CampaignDocument
			if err := json.Unmarshal([]byte(out.Content), &document); err != nil {
				t.Fatal(err)
			}
			if document.Summary.ByReproduction["INCONCLUSIVE"] != 1 || (*document.Reproduction)[0].Status != "INCONCLUSIVE" {
				t.Fatal("reproduction summary disagrees with the recorded status")
			}
		}
	}
}
