package cli

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/db"
	"ffuuzz/internal/engine"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"ffuuzz/internal/traffic"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Only immutable evidence capture uses bounded readers. Task ownership, claims,
// permission checks and all request accounting use the actual PostgreSQL store.
type attemptE2EFixture struct {
	base         attemptServiceFixture
	service      *autopilot.TaskService
	ops          *operations.Service
	engine       *engine.Engine
	store        *db.AutopilotStore
	task         string
	source       contract.AttemptSource
	attempt      *contract.ReproductionAttempt
	input        *preparedAttemptInput
	executor     *preparedAttemptExecutor
	artifactPath string
	raw          []byte
	findings     *attemptArtifactFindingReader
	receipts     *attemptArtifactReceiptReader
	transport    func(*http.Request) (*http.Response, error)
	sends        atomic.Int64
}

type attemptE2ETransport func(*http.Request) (*http.Response, error)

func (f attemptE2ETransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func attemptE2EResponse(request *http.Request, status int) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Request: request, Body: io.NopCloser(strings.NewReader("PRIVATE_FIXTURE_RESPONSE"))}
}

func newAttemptE2EFixture(t *testing.T) *attemptE2EFixture {
	t.Helper()
	return newAttemptE2EFixtureWithOptions(t, attemptE2EOptions{})
}

type attemptE2EOptions struct {
	reserveOnly   bool
	noAttempt     bool
	authenticated bool
}

func newAttemptE2EFixtureWithOptions(t *testing.T, options attemptE2EOptions) *attemptE2EFixture {
	t.Helper()
	f := &attemptE2EFixture{}
	limits := contract.DefaultLimits()
	limits.DurationSeconds, limits.Rate = 600, 1000
	f.base = newAttemptServiceFixtureWithOptions(t, attemptServiceFixtureOptions{
		limits:        &limits,
		artifactRunID: uuid.NewString(),
		authenticated: options.authenticated,
		artifact: func(source contract.AttemptSource) []byte {
			control := model.RecordingSession{SchemaVersion: 1, EntryCount: 1, Entries: []model.Exchange{{RequestID: "saved-request", Request: model.RequestData{Method: "GET", Path: "/fixture"}}}}
			if options.authenticated {
				control.Entries[0].Request.Headers = map[string][]string{"Authorization": {"PRIVATE_FIXTURE_AUTHORIZATION"}, "Cookie": {"session=PRIVATE_FIXTURE_COOKIE"}}
			}
			candidate := control
			candidate.Entries = append([]model.Exchange(nil), control.Entries...)
			candidate.Entries[0].Request.Query = "trigger"
			index := 0
			f.raw = rolePipelineJSON(t, model.ArtifactPayload{
				SchemaVersion: 2, FindingID: source.FindingID, CampaignID: source.CampaignID, RunID: source.ArtifactRunID,
				Target: model.TargetURL{BaseURL: "http://fixture.invalid"}, Session: candidate,
				FailureCriterion:     model.FailureCriterion{Type: model.FindingServerError, TimeoutMs: 10000, HTTPStatus: 500},
				MatchedExchangeIndex: &index, ServerErrorControlSession: &control, MutationSeed: 9007199254740993,
			})
			return f.raw
		},
	})
	f.service, f.store, f.task, f.source = f.base.service, f.base.store.AutopilotStore, f.base.task, f.base.source
	dir, relative := t.TempDir(), "saved/input.json"
	if err := artifactio.Write(context.Background(), dir, relative, f.raw); err != nil {
		t.Fatal(err)
	}
	f.artifactPath = filepath.Join(dir, relative)
	f.findings = &attemptArtifactFindingReader{row: model.Finding{ID: f.source.FindingID, ArtifactID: f.source.ArtifactID, CampaignID: f.source.CampaignID, RunID: f.source.ArtifactRunID, Type: model.FindingServerError}}
	f.receipts = &attemptArtifactReceiptReader{row: model.Artifact{ID: f.source.ArtifactID, FindingID: f.source.FindingID, State: "READY", FilePath: relative, SizeBytes: f.source.ArtifactSizeBytes, SHA256: f.source.ArtifactSHA256}}
	f.transport = func(request *http.Request) (*http.Response, error) {
		status := http.StatusOK
		if request.URL.RawQuery == "trigger" {
			status = http.StatusInternalServerError
		}
		return attemptE2EResponse(request, status), nil
	}
	global := traffic.New(2, 1000000)
	f.engine = engine.NewEngine(nil, nil, nil, nil, "/PRIVATE_UNUSED_ARTIFACTS", zerolog.Nop(), engine.WithReplayClient(&http.Client{Transport: attemptE2ETransport(func(request *http.Request) (*http.Response, error) {
		f.sends.Add(1)
		return f.transport(request)
	})}), engine.WithTrafficController(global))
	f.ops = operations.NewEphemeral(operations.Config{Findings: f.findings, Artifacts: f.receipts, ArtifactDir: dir, PreparedReproduction: f.engine})
	// Registered after the database fixture, so owned calls and their local
	// transports drain before the task service, database and schema disappear.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := f.ops.Close(ctx); err != nil {
			t.Error("prepared operations did not drain", err)
		}
		if err := f.engine.StopAll(ctx); err != nil {
			t.Error("prepared engine did not drain", err)
		}
		if err := global.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	if options.noAttempt {
		return f
	}
	var err error
	f.attempt, err = f.service.ReserveReproductionAttempt(context.Background(), autopilot.ReserveAttemptRequest{Command: f.base.command(t, "reserve-e2e"), DelegationID: f.base.delegate, Source: f.source, Runs: 3})
	if err != nil {
		t.Fatal(err)
	}
	if !options.reserveOnly {
		f.attempt, err = f.service.ClaimReproductionAttempt(context.Background(), autopilot.AttemptRequest{Command: f.base.command(t, "claim-e2e"), AttemptID: f.attempt.ID})
		if err != nil {
			t.Fatal(err)
		}
	}
	preparer, err := newAttemptArtifactPreparer(f.service, f.ops.FindingService)
	if err != nil {
		t.Fatal(err)
	}
	f.input, err = preparer.Prepare(context.Background(), f.task, f.attempt.ID)
	if err != nil {
		t.Fatal("owned input could not be prepared", err)
	}
	f.executor, err = newPreparedAttemptExecutor(f.service, f.ops.FindingService)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// Some lower-level fixtures deliberately leave a claim spent without saving an
// outcome so that orphan recovery and direct evaluator cancellation can be tested.
func (f *attemptE2EFixture) runWithoutSettlement(ctx context.Context, claimID string) (model.ReproductionResult, error) {
	record, err := f.executor.executionRecord(ctx, f.input, claimID)
	if err != nil {
		return model.ReproductionResult{}, err
	}
	bound, release, err := f.service.BindReproductionTraffic(ctx, f.task, f.attempt.ID, claimID, nil)
	if err != nil {
		return model.ReproductionResult{}, err
	}
	defer release()
	return f.ops.FindingService.ReproducePrepared(bound, f.input.artifact, record.Runs)
}

// The fixture owns a preclaimed attempt. Let the production owner handle
// admission, saved terminal observations and settlement with the same runner as AttemptHost.
func (f *attemptE2EFixture) executePrepared(ctx context.Context, claimID string) (*contract.ReproductionAttempt, error) {
	return f.service.ExecuteReproductionAttempt(ctx, autopilot.ExecuteAttemptRequest{
		TaskID: f.task, AttemptID: f.attempt.ID, ClaimID: claimID,
	}, f.executor.runnerFor(f.input))
}
