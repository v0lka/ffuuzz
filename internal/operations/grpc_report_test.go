package operations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
)

// Alternate stores exercise the same privacy boundary used by REST and MCP.
type nativeReportStore struct {
	snapshot *model.GRPCCampaignReportSnapshot
	err      error
	calls    atomic.Int32
}

func (s *nativeReportStore) GRPCCampaignReportSnapshot(context.Context, string) (*model.GRPCCampaignReportSnapshot, error) {
	s.calls.Add(1)
	return s.snapshot, s.err
}

func nativeReportSnapshot() model.GRPCCampaignReportSnapshot {
	now := time.Now().UTC()
	id, schema := uuid.NewString(), uuid.NewString()
	s := model.GRPCCampaignReportSnapshot{AsOf: now, Campaign: model.GRPCCampaign{ID: id, SchemaID: schema, Method: "/example.Service/Call", Status: "FINISHED", CreatedAt: now, UpdatedAt: now, Tests: 4, CallsIssued: 48, MaxRPCs: 48, Findings: 4, Stats: model.GRPCReplayStats{Attempts: 48, MessagesSent: 96, MessagesReceived: 144}, ErrorCode: "PRIVATE_ERROR"}}
	for i := range 4 {
		f := model.GRPCReportFinding{ID: uuid.NewString(), CampaignID: id, SchemaID: schema, Method: s.Campaign.Method, CreatedAt: now,
			Criterion: model.GRPCReportCriterion{Kind: "GRPC_STATUS_CHANGE", StatusCode: 13}, Operator: "field_removal", Field: "name", Confirmed: true, Runs: 3, Matched: 3, EvidenceStored: true}
		if i == 1 || i == 2 {
			value := i == 1
			f.Reproduced, f.ReproductionCalls = &value, 9
			f.ReproductionStats = model.GRPCReplayStats{Attempts: 9, MessagesSent: 18}
		}
		if i == 3 {
			f.ReproductionCalls = 1
		}
		s.Findings = append(s.Findings, f)
	}
	return s
}

func TestNativeCampaignReportFormatsAndRecordedResults(t *testing.T) {
	snapshot := nativeReportSnapshot()
	store := &nativeReportStore{snapshot: &snapshot}
	s := NewEphemeral(Config{GRPCReports: store})
	defer func() { _ = s.Close(context.Background()) }()
	for _, format := range []string{"json", "html", "csv", "markdown", "pdf"} {
		out, err := s.CampaignReport(context.Background(), CampaignReportInput{CampaignID: snapshot.Campaign.ID, Protocol: "grpc", Options: findingreport.CampaignOptions{Format: format}})
		if err != nil || out == nil || !out.Redacted {
			t.Fatal(format, err)
		}
		if strings.Contains(out.Content, "PRIVATE_") || strings.Contains(out.Content, "requested_runs") || strings.Contains(out.Content, `"severity"`) {
			t.Fatal("private or misleading HTTP metadata in native report")
		}
		if format == "pdf" {
			data, err := out.ContentBytes()
			if err != nil || !bytes.HasPrefix(data, []byte("%PDF-")) || !bytes.HasSuffix(bytes.TrimSpace(data), []byte("%%EOF")) {
				t.Fatal("invalid native PDF", err)
			}
		}
		if format == "json" {
			var d findingreport.GRPCCampaignDocument
			if err := json.Unmarshal([]byte(out.Content), &d); err != nil || d.Protocol != "grpc" || d.Interim || len(*d.Findings) != 4 || d.Campaign.Stats.MessagesSent != 96 || d.Campaign.CallsIssued != 48 {
				t.Fatal("invalid native document", err)
			}
			for _, state := range []string{"NOT_RUN", "REPRODUCED", "NOT_REPRODUCED", "INCOMPLETE"} {
				if d.Summary.ByReproduction[state] != 1 {
					t.Fatal("confirmation was confused with later reproduction", d.Summary)
				}
			}
			for _, e := range *d.Evidence {
				if !e.Stored || e.ContentsExported || e.IntegrityVerified {
					t.Fatal("evidence privacy or provenance overstated", e)
				}
			}
		}
	}
	// Selecting a section removes fields belonging to the other sections.
	out, err := s.CampaignReport(context.Background(), CampaignReportInput{CampaignID: snapshot.Campaign.ID, Protocol: "grpc", Options: findingreport.CampaignOptions{Format: "json", Preset: "executive"}})
	if err != nil || strings.Contains(out.Content, `"criterion"`) || strings.Contains(out.Content, `"evidence"`) || strings.Contains(out.Content, `"reproduction_stats"`) {
		t.Fatal("native executive preset ignored", err)
	}
	if snapshot.Campaign.ErrorCode != "PRIVATE_ERROR" || snapshot.Findings[1].Reproduced == nil || !*snapshot.Findings[1].Reproduced {
		t.Fatal("report mutated stored state")
	}
}

func TestNativeCampaignReportValidationAndCompleteBudget(t *testing.T) {
	snapshot := nativeReportSnapshot()
	store := &nativeReportStore{snapshot: &snapshot}
	s := NewEphemeral(Config{GRPCReports: store})
	defer func() { _ = s.Close(context.Background()) }()
	good := CampaignReportInput{CampaignID: snapshot.Campaign.ID, Protocol: "grpc", Options: findingreport.CampaignOptions{Format: "json"}}
	bad := good
	bad.Protocol = "PRIVATE_OTHER"
	if _, err := s.CampaignReport(context.Background(), bad); PublicError(err).Code != "INVALID_PROTOCOL" || store.calls.Load() != 0 {
		t.Fatal("invalid protocol accessed storage", err)
	}
	// The default protocol does not fall back to a same-ID native campaign.
	bad.Protocol = ""
	if _, err := s.CampaignReport(context.Background(), bad); PublicError(err).Code != "REPORT_UNAVAILABLE" || store.calls.Load() != 0 {
		t.Fatal("implicit protocol fallback", err)
	}
	for _, alter := range []func(*model.GRPCCampaignReportSnapshot){
		func(v *model.GRPCCampaignReportSnapshot) { v.AsOf = time.Time{} },
		func(v *model.GRPCCampaignReportSnapshot) { v.Findings[0].CampaignID = uuid.NewString() },
		func(v *model.GRPCCampaignReportSnapshot) { v.Findings[0].SchemaID = uuid.NewString() },
		func(v *model.GRPCCampaignReportSnapshot) { v.Findings[1].ID = v.Findings[0].ID },
		func(v *model.GRPCCampaignReportSnapshot) { v.Campaign.Stats.Attempts = -1 },
		func(v *model.GRPCCampaignReportSnapshot) { v.Findings[0].Matched = 99 },
		func(v *model.GRPCCampaignReportSnapshot) { v.Findings[0].Criterion.StatusCode = 500 },
	} {
		v := nativeReportSnapshot()
		alter(&v)
		if _, err := safeGRPCReportSnapshot(context.Background(), v, v.Campaign.ID); err == nil {
			t.Fatal("accepted inconsistent snapshot")
		}
	}
	store.err = model.ErrReportLimit
	if out, err := s.CampaignReport(context.Background(), good); out != nil || PublicError(err).Code != "REPORT_TOO_LARGE" {
		t.Fatal("partial report on budget exhaustion", err)
	}
	store.err = nil
	store.snapshot = nil
	if _, err := s.CampaignReport(context.Background(), good); PublicError(err).Code != "NOT_FOUND" {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.CampaignReport(ctx, good); !errors.Is(err, context.Canceled) {
		t.Fatal("report ignored cancellation", err)
	}
}

// Embedding the unused interface makes any accidental action fail immediately.
type nativeProgressFlow struct {
	GRPCFlow
	mu sync.Mutex
	c  model.GRPCCampaign
}

func (f *nativeProgressFlow) Campaign(ctx context.Context, id string) (*model.GRPCCampaign, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if id != f.c.ID {
		return nil, model.ErrGRPCNotFound
	}
	c := f.c
	return &c, nil
}

func TestNativeProgressResumeTerminalStatesAndObserverCancellation(t *testing.T) {
	flow := &nativeProgressFlow{c: nativeReportSnapshot().Campaign}
	flow.c.Status = "RUNNING"
	s := NewEphemeral(Config{GRPCFlow: flow})
	defer func() { _ = s.Close(context.Background()) }()
	in := ProgressInput{Kind: "grpc_campaign", ID: flow.c.ID, WaitSeconds: 1}
	ctx, cancel := context.WithCancel(context.Background())
	_, err := s.WatchProgress(ctx, in, func(_ context.Context, p ProgressSnapshot) error {
		if p.Terminal || p.RequestsSent != 0 || p.RequestsAttempted != 0 || p.RPCCallsIssued != 48 || p.RPCMessagesSent != 96 {
			t.Error("native and HTTP progress mixed", p)
		}
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || flow.c.Status != "RUNNING" {
		t.Fatal("canceling observer changed native work", err)
	}
	result, err := s.WatchProgress(context.Background(), in, nil)
	if err != nil || !result.WindowExpired || result.Snapshot.Terminal {
		t.Fatal(result, err)
	}
	for _, state := range []string{"FINISHED", "STOPPED", "FAILED", "INTERRUPTED"} {
		flow.c.Status = state
		result, err := s.WatchProgress(context.Background(), in, nil)
		if err != nil || !result.Snapshot.Terminal || result.Snapshot.Status != state || result.WindowExpired {
			t.Fatal(result, err)
		}
	}
	flow.c.Status = "PRIVATE_PATH"
	if _, err := s.WatchProgress(context.Background(), in, func(context.Context, ProgressSnapshot) error { t.Error("private status emitted"); return nil }); PublicError(err).Code != "INVALID_STATE" {
		t.Fatal(err)
	}
}

type nativeReportStoreFunc func(context.Context, string) (*model.GRPCCampaignReportSnapshot, error)

func (f nativeReportStoreFunc) GRPCCampaignReportSnapshot(ctx context.Context, id string) (*model.GRPCCampaignReportSnapshot, error) {
	return f(ctx, id)
}

// HTTP and gRPC exports compete for the same bounded report slots.
func TestNativeAndHTTPReportShareAdmissionAndCancellation(t *testing.T) {
	started := make(chan struct{}, 2)
	native := nativeReportStoreFunc(func(ctx context.Context, _ string) (*model.GRPCCampaignReportSnapshot, error) {
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	httpStore := reportStoreFunc(func(context.Context, string) (*model.CampaignReportSnapshot, error) {
		t.Error("busy report accessed HTTP storage")
		return nil, nil
	})
	s := NewEphemeral(Config{GRPCReports: native, Reports: httpStore})
	defer func() { _ = s.Close(context.Background()) }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := s.CampaignReport(ctx, CampaignReportInput{CampaignID: uuid.NewString(), Protocol: "grpc"})
			done <- err
		}()
	}
	for range 2 {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("native report not admitted")
		}
	}
	if _, err := s.CampaignReport(ctx, CampaignReportInput{CampaignID: uuid.NewString()}); PublicError(err).Code != "REPORT_BUSY" {
		t.Fatal("protocols bypassed shared admission", err)
	}
	cancel()
	for range 2 {
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal("native report cancellation lost", err)
		}
	}
	// Both report slots must be usable again through the application admission path.
	for range 2 {
		_, finish, err := s.beginReport(context.Background())
		if err != nil {
			t.Fatal("native reports retained their slots", err)
		}
		defer finish()
	}
}
