package operations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	autopilotcontract "ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
	"ffuuzz/internal/traffic"
)

type preparedReproductionRunnerFunc func(context.Context, model.ArtifactPayload, int) (model.ReproductionResult, error)

func (f preparedReproductionRunnerFunc) RunPreparedReproduction(ctx context.Context, input model.ArtifactPayload, runs int) (model.ReproductionResult, error) {
	return f(ctx, input, runs)
}

func preparedReproductionService(t *testing.T, cfg Config) *Service {
	t.Helper()
	s := NewEphemeral(cfg)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Error("prepared reproduction did not drain", err)
		}
	})
	return s
}

func preparedReproductionGuard(t *testing.T, root context.Context) *traffic.HTTPGuard {
	t.Helper()
	lane := traffic.New(1, 100)
	t.Cleanup(func() {
		if err := lane.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return &traffic.HTTPGuard{
		Context: root, Lane: lane,
		Check:         func(context.Context, *http.Request) error { return nil },
		Admit:         func(context.Context, *http.Request) (func(), error) { return func() {}, nil },
		CheckRedirect: func(*http.Request, []*http.Request) error { return nil },
	}
}

func preparedReproductionInput(t *testing.T, f *artifactVerificationFixture) *PreparedFindingArtifact {
	t.Helper()
	input, err := f.service(t).PrepareFindingArtifact(context.Background(), f.expected)
	if err != nil || input == nil {
		t.Fatal("could not prepare test input", input, err)
	}
	return input
}

func requirePreparedReproductionFailure(t *testing.T, result model.ReproductionResult, err error, code string) {
	t.Helper()
	if !reflect.DeepEqual(result, model.ReproductionResult{}) || err == nil || PublicError(err).Code != code {
		t.Fatalf("expected empty result and %s, got %+v and %v", code, result, err)
	}
	if strings.Contains(err.Error(), "PRIVATE") || strings.Contains(PublicError(err).Message, "PRIVATE") {
		t.Fatal("prepared reproduction exposed a private failure")
	}
}

func TestReproducePreparedConsumesCapturedInputAfterDeletionWithoutStorage(t *testing.T) {
	f := newPreparedArtifactCaptureFixture(t)
	input := preparedReproductionInput(t, f)
	originalData, originalMetadata := input.data, input.Metadata()
	if err := os.Remove(filepath.Join(f.dir, f.receipt.FilePath)); err != nil {
		t.Fatal(err)
	}
	// This service has no finding/artifact stores or directory. Executing the
	// captured input must not resolve the current publication again.
	guard := preparedReproductionGuard(t, context.Background())
	want := model.ReproductionResult{Verdict: "CONFIRMED", Runs: 3, CompletedRuns: 3, MatchedRuns: 3, HealthyControls: 3}
	calls := 0
	s := preparedReproductionService(t, Config{PreparedReproduction: preparedReproductionRunnerFunc(func(ctx context.Context, payload model.ArtifactPayload, runs int) (model.ReproductionResult, error) {
		calls++
		if traffic.HTTPGuardFromContext(ctx) != guard || ctx.Err() != nil {
			t.Fatal("runner lost the trusted traffic guard")
		}
		if runs != 3 || payload.MutationSeed != 9007199254740993 || payload.FindingID != f.expected.FindingID || payload.RunID != f.expected.ArtifactRunID || payload.Session.Entries[0].Request.Path != "/PRIVATE_PATH" || payload.Session.Entries[0].Request.Headers["Authorization"][0] != "PRIVATE_CREDENTIAL" || payload.ServerErrorControlSession == nil {
			t.Fatal("runner did not receive the exact captured input")
		}
		return want, nil
	})})
	got, err := s.ReproducePrepared(traffic.WithHTTPGuard(context.Background(), guard), input, 3)
	if err != nil || !reflect.DeepEqual(got, want) || calls != 1 {
		t.Fatal("prepared result was not returned synchronously", got, err, calls)
	}
	if f.findingReads != 1 || f.receiptReads != 1 || input.data != originalData || input.Metadata() != originalMetadata {
		t.Fatal("execution reread or changed the immutable source")
	}
}

func TestReproducePreparedOwnsFreshNestedInputForEveryInvocation(t *testing.T) {
	f := newPreparedArtifactCaptureFixture(t)
	var payload model.ArtifactPayload
	if err := json.Unmarshal(f.data, &payload); err != nil {
		t.Fatal(err)
	}
	minimum := 1.0
	payload.Session.Entries[0].Response.Headers = map[string][]string{"X-Test": {"original"}}
	payload.Session.Entries[0].Request.SchemaHints = []model.ParameterHint{{Name: "value", Minimum: &minimum, Enum: []string{"original"}}}
	payload.Session.Entries[0].ReplayState = &model.ReplayState{Step: "original", Bindings: []model.ValueBinding{{RecordedValue: "original"}}, ExpectedSources: []model.ValueRef{{Key: "original"}}}
	payload.MutationOps = []string{"original"}
	payload.OperatorsByExchange = [][]string{{"original"}}
	payload.ServerErrorExtractionRules = []model.ExtractionRule{{Name: "token", Source: "body", Regex: "(original)"}}
	payload.MutationTrace = &model.MutationTrace{Version: 1, RequestIDs: []string{"original"}, ChangesByExchange: [][]model.MutationChange{{{OldValue: "original"}}}}
	f.setData(t, preparedValidationJSON(t, payload))
	input := preparedReproductionInput(t, f)
	originalData, originalMetadata := input.data, input.Metadata()
	// Decode through the same strict typed representation, bypassing the
	// artifact's legacy compatibility decoder for the expected value as well.
	type plainPayload model.ArtifactPayload
	var expected plainPayload
	if err := json.Unmarshal([]byte(originalData), &expected); err != nil {
		t.Fatal(err)
	}
	calls := 0
	s := preparedReproductionService(t, Config{PreparedReproduction: preparedReproductionRunnerFunc(func(_ context.Context, got model.ArtifactPayload, runs int) (model.ReproductionResult, error) {
		calls++
		if !reflect.DeepEqual(got, model.ArtifactPayload(expected)) || runs != 3 {
			t.Fatal("a previous consumer changed the next invocation")
		}
		got.Session.Entries[0].Request.Headers["Authorization"][0] = "changed"
		got.Session.Entries[0].Response.Headers["X-Test"][0] = "changed"
		got.Session.Entries[0].Request.SchemaHints[0].Enum[0] = "changed"
		*got.Session.Entries[0].Request.SchemaHints[0].Minimum = 5
		got.Session.Entries[0].ReplayState.Bindings[0].RecordedValue = "changed"
		got.Session.Entries[0].ReplayState.ExpectedSources[0].Key = "changed"
		got.MutationOps[0], got.OperatorsByExchange[0][0] = "changed", "changed"
		got.ServerErrorControlSession.Entries[0].Request.Headers["Authorization"][0] = "changed"
		got.ServerErrorExtractionRules[0].Regex = "changed"
		*got.MatchedExchangeIndex = 10
		got.MutationTrace.RequestIDs[0] = "changed"
		got.MutationTrace.ChangesByExchange[0][0].OldValue = "changed"
		return model.ReproductionResult{Runs: runs}, nil
	})})
	ctx := traffic.WithHTTPGuard(context.Background(), preparedReproductionGuard(t, context.Background()))
	for range 2 {
		if _, err := s.ReproducePrepared(ctx, input, 3); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 || input.data != originalData || input.Metadata() != originalMetadata || f.findingReads != 1 || f.receiptReads != 1 {
		t.Fatal("execution changed the sealed input or reread its source")
	}
}

func TestReproducePreparedKeepsExactRunBounds(t *testing.T) {
	input := preparedReproductionInput(t, newPreparedArtifactCaptureFixture(t))
	for _, runs := range []int{-1, 0, 1, 2, 3, 20, 21} {
		t.Run(fmt.Sprint(runs), func(t *testing.T) {
			calls := 0
			s := preparedReproductionService(t, Config{PreparedReproduction: preparedReproductionRunnerFunc(func(_ context.Context, _ model.ArtifactPayload, got int) (model.ReproductionResult, error) {
				calls++
				if got != runs {
					t.Fatal("run count was silently clamped", got)
				}
				return model.ReproductionResult{Runs: got}, nil
			})})
			ctx := traffic.WithHTTPGuard(context.Background(), preparedReproductionGuard(t, context.Background()))
			result, err := s.ReproducePrepared(ctx, input, runs)
			if runs < 3 || runs > 20 {
				requirePreparedReproductionFailure(t, result, err, "INVALID_RUNS")
				if calls != 0 {
					t.Fatal("invalid run count reached the consumer")
				}
			} else if err != nil || calls != 1 || result.Runs != runs {
				t.Fatal("valid run count did not reach the consumer unchanged", result, err, calls)
			}
		})
	}
}

func TestReproducePreparedRequiresInputGuardAndLiveService(t *testing.T) {
	input := preparedReproductionInput(t, newPreparedArtifactCaptureFixture(t))
	for _, scenario := range []string{"nil_input", "zero_input", "old_schema", "invalid_capture", "no_guard", "empty_guard", "no_root", "no_lane", "no_check", "no_admit", "no_redirect", "no_runner", "no_coordinator", "shutdown", "cancelled_caller", "cancelled_root"} {
		t.Run(scenario, func(t *testing.T) {
			calls := 0
			runner := preparedReproductionRunnerFunc(func(context.Context, model.ArtifactPayload, int) (model.ReproductionResult, error) {
				calls++
				return model.ReproductionResult{}, nil
			})
			s := preparedReproductionService(t, Config{PreparedReproduction: runner})
			root, cancelRoot := context.WithCancel(context.Background())
			defer cancelRoot()
			caller, cancelCaller := context.WithCancel(context.Background())
			defer cancelCaller()
			guard := preparedReproductionGuard(t, root)
			selected := input
			code := "PREPARED_GUARD_REQUIRED"
			switch scenario {
			case "nil_input":
				selected, code = nil, "INVALID_PREPARED_INPUT"
			case "zero_input":
				selected, code = &PreparedFindingArtifact{}, "INVALID_PREPARED_INPUT"
			case "old_schema":
				copy := *input
				copy.metadata.SchemaVersion = 1
				selected, code = &copy, "INVALID_PREPARED_INPUT"
			case "invalid_capture":
				copy := *input
				copy.data = "PRIVATE_INVALID_JSON"
				selected, code = &copy, "INVALID_PREPARED_INPUT"
			case "no_guard":
				guard = nil
			case "empty_guard":
				guard = &traffic.HTTPGuard{}
			case "no_root":
				guard.Context = nil
			case "no_lane":
				guard.Lane = nil
			case "no_check":
				guard.Check = nil
			case "no_admit":
				guard.Admit = nil
			case "no_redirect":
				guard.CheckRedirect = nil
			case "no_runner":
				s.FindingService.cfg.PreparedReproduction, code = nil, "UNAVAILABLE"
			case "no_coordinator":
				s.FindingService.coordinator, code = nil, "UNAVAILABLE"
			case "shutdown":
				if err := s.Close(context.Background()); err != nil {
					t.Fatal(err)
				}
				code = "UNAVAILABLE"
			case "cancelled_caller":
				cancelCaller()
				code = "CANCELED"
			case "cancelled_root":
				cancelRoot()
				code = "CANCELED"
			}
			ctx := caller
			if guard != nil {
				ctx = traffic.WithHTTPGuard(ctx, guard)
			}
			result, err := s.ReproducePrepared(ctx, selected, 3)
			requirePreparedReproductionFailure(t, result, err, code)
			if calls != 0 {
				t.Fatal("rejected input reached the consumer")
			}
			if code == "CANCELED" && !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation lost its identity", err)
			}
		})
	}
}

func TestReproducePreparedKeepsTypedAdmissionErrorsPrivate(t *testing.T) {
	input := preparedReproductionInput(t, newPreparedArtifactCaptureFixture(t))
	privateCause := errors.New("PRIVATE_TARGET_CREDENTIAL")
	for name, cause := range map[string]error{
		"permission": autopilotcontract.ErrPermission,
		"budget":     autopilotcontract.ErrBudget,
		"stopped":    autopilotcontract.ErrStopped,
		"local":      privateCause,
		"public_alias": &Error{
			Code: "PRIVATE_CODE", Message: "PRIVATE_STORE_MESSAGE", Kind: KindInternal,
		},
	} {
		t.Run(name, func(t *testing.T) {
			wrapped := traffic.WrapHTTPGuardError(fmt.Errorf("PRIVATE_DISPATCH: %w", cause))
			s := preparedReproductionService(t, Config{PreparedReproduction: preparedReproductionRunnerFunc(func(context.Context, model.ArtifactPayload, int) (model.ReproductionResult, error) {
				return model.ReproductionResult{Verdict: "CONFIRMED", Runs: 3}, wrapped
			})})
			ctx := traffic.WithHTTPGuard(context.Background(), preparedReproductionGuard(t, context.Background()))
			result, err := s.ReproducePrepared(ctx, input, 3)
			requirePreparedReproductionFailure(t, result, err, "PREPARED_REPRODUCTION_DENIED")
			if !errors.Is(err, cause) || errors.Unwrap(err) != nil || PublicError(err).Kind != KindUnprocessable {
				t.Fatal("admission identity or safe error boundary was lost", err)
			}
			var raw *traffic.HTTPGuardError
			if errors.As(err, &raw) {
				t.Fatal("caller can unwrap private dispatch details")
			}
			public := PublicError(err)
			public.Message = "PRIVATE_EDIT"
			if strings.Contains(err.Error(), "PRIVATE") || strings.Contains(PublicError(err).Message, "PRIVATE") {
				t.Fatal("editing the returned public error changed the retained safe error")
			}
		})
	}
}

func TestReproducePreparedRedactsUnknownErrorsAndNormalizesCancellation(t *testing.T) {
	input := preparedReproductionInput(t, newPreparedArtifactCaptureFixture(t))
	for _, scenario := range []string{"unknown", "private_public_error", "cancelled", "deadline", "guard_cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			cause := errors.New("PRIVATE_TARGET_FAILURE")
			code := "PREPARED_REPRODUCTION_FAILED"
			var identity error
			switch scenario {
			case "private_public_error":
				cause = &Error{Code: "PRIVATE_CODE", Message: "PRIVATE_MESSAGE", Kind: KindInvalid}
			case "cancelled":
				identity, code = context.Canceled, "CANCELED"
				cause = fmt.Errorf("PRIVATE: %w", identity)
			case "deadline":
				identity, code = context.DeadlineExceeded, "TIMEOUT"
				cause = fmt.Errorf("PRIVATE: %w", identity)
			case "guard_cancelled":
				identity, code = context.Canceled, "CANCELED"
				cause = traffic.WrapHTTPGuardError(fmt.Errorf("PRIVATE: %w", identity))
			}
			s := preparedReproductionService(t, Config{PreparedReproduction: preparedReproductionRunnerFunc(func(context.Context, model.ArtifactPayload, int) (model.ReproductionResult, error) {
				return model.ReproductionResult{Verdict: "CONFIRMED", Runs: 3}, cause
			})})
			ctx := traffic.WithHTTPGuard(context.Background(), preparedReproductionGuard(t, context.Background()))
			result, err := s.ReproducePrepared(ctx, input, 3)
			requirePreparedReproductionFailure(t, result, err, code)
			if identity != nil && !errors.Is(err, identity) {
				t.Fatal("cancellation identity was lost")
			}
			if identity == nil && (errors.Is(err, cause) || errors.Unwrap(err) != nil) {
				t.Fatal("unknown runner error escaped the application boundary")
			}
		})
	}
}

func TestReproducePreparedCancellationCannotReturnSuccess(t *testing.T) {
	input := preparedReproductionInput(t, newPreparedArtifactCaptureFixture(t))
	for _, source := range []string{"caller", "task_root"} {
		t.Run(source, func(t *testing.T) {
			caller, cancelCaller := context.WithCancel(context.Background())
			defer cancelCaller()
			root, cancelRoot := context.WithCancel(context.Background())
			defer cancelRoot()
			s := preparedReproductionService(t, Config{PreparedReproduction: preparedReproductionRunnerFunc(func(ctx context.Context, _ model.ArtifactPayload, _ int) (model.ReproductionResult, error) {
				if source == "caller" {
					cancelCaller()
				} else {
					cancelRoot()
				}
				select {
				case <-ctx.Done():
				case <-time.After(2 * time.Second):
					t.Fatal("trusted cancellation did not reach the consumer")
				}
				return model.ReproductionResult{Verdict: "CONFIRMED", Runs: 3}, nil
			})})
			result, err := s.ReproducePrepared(traffic.WithHTTPGuard(caller, preparedReproductionGuard(t, root)), input, 3)
			requirePreparedReproductionFailure(t, result, err, "CANCELED")
			if !errors.Is(err, context.Canceled) {
				t.Fatal("late cancellation was replaced by a successful observation")
			}
		})
	}
}

func TestReproducePreparedCloseCancelsAndDrainsSynchronousConsumer(t *testing.T) {
	input := preparedReproductionInput(t, newPreparedArtifactCaptureFixture(t))
	started, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	s := preparedReproductionService(t, Config{PreparedReproduction: preparedReproductionRunnerFunc(func(ctx context.Context, _ model.ArtifactPayload, _ int) (model.ReproductionResult, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		<-release
		return model.ReproductionResult{Verdict: "CONFIRMED"}, nil
	})})
	ctx := traffic.WithHTTPGuard(context.Background(), preparedReproductionGuard(t, context.Background()))
	finished := make(chan error, 1)
	go func() {
		result, err := s.ReproducePrepared(ctx, input, 3)
		if !reflect.DeepEqual(result, model.ReproductionResult{}) {
			finished <- errors.New("cancelled consumer returned a result")
			return
		}
		finished <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("consumer did not start")
	}
	closed := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		closed <- s.Close(ctx)
	}()
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("service close did not cancel the consumer")
	}
	select {
	case err := <-closed:
		close(release)
		t.Fatal("service close returned before the consumer finished", err)
	default:
	}
	close(release)
	if err := <-finished; !errors.Is(err, context.Canceled) {
		t.Fatal("service shutdown became a successful result", err)
	}
	if err := <-closed; err != nil {
		t.Fatal("service did not drain after consumer release", err)
	}
}

func TestReproducePreparedKeepsMLPauseGate(t *testing.T) {
	for _, kind := range []model.FindingType{model.FindingEmbedding, model.FindingIsolationForest, model.FindingServerError} {
		t.Run(string(kind), func(t *testing.T) {
			f := newPreparedArtifactCaptureFixture(t)
			var payload model.ArtifactPayload
			if err := json.Unmarshal(f.data, &payload); err != nil {
				t.Fatal(err)
			}
			payload.FailureCriterion.Type, f.finding.Type = kind, kind
			f.setData(t, preparedValidationJSON(t, payload))
			input := preparedReproductionInput(t, f)
			calls := 0
			s := preparedReproductionService(t, Config{MLPaused: true, PreparedReproduction: preparedReproductionRunnerFunc(func(context.Context, model.ArtifactPayload, int) (model.ReproductionResult, error) {
				calls++
				return model.ReproductionResult{Runs: 3}, nil
			})})
			ctx := traffic.WithHTTPGuard(context.Background(), preparedReproductionGuard(t, context.Background()))
			result, err := s.ReproducePrepared(ctx, input, 3)
			if kind == model.FindingServerError {
				if err != nil || calls != 1 || result.Runs != 3 {
					t.Fatal("ML pause blocked ordinary prepared input", result, err, calls)
				}
			} else {
				requirePreparedReproductionFailure(t, result, err, "ML_PAUSED")
				if calls != 0 || PublicError(err).Kind != KindConflict {
					t.Fatal("paused ML input reached the consumer")
				}
			}
		})
	}
}
