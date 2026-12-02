package grpcflow

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/model"
	grpcmutate "ffuuzz/internal/mutate/grpc"
)

// Execution and returned snapshots must not share caller-owned manifest fields.
func TestRunManifestPersistsResolvedSettingsWithoutSecrets(t *testing.T) {
	s, history, target, in := fixture(t)
	target.block, target.entered = true, make(chan struct{})
	in.Seed = math.MaxInt64
	in.MaxTests, in.MaxRPCs, in.DurationSec, in.RPS, in.ConfirmRuns = 0, 0, 0, 0, 0
	in.Operators = nil
	in.Request.Metadata = map[string][]string{"authorization": {"PRIVATE_TOKEN"}}
	started, err := s.Start(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	waitLifecycle(t, target.entered)
	if started.Run == nil {
		t.Fatal("accepted run has no manifest")
	}
	started.Run.Seed = 1
	started.Run.Operators[0] = "PRIVATE_OPERATOR"
	*started.StartedAt = time.Time{}
	if _, err := s.Stop(context.Background(), started.ID); err != nil {
		t.Fatal(err)
	}
	finished := waitCampaign(t, s, started.ID)
	m := finished.Run
	if m == nil || m.ID != started.ID || m.ConfigVersion != model.GRPCRunConfigVersion || m.AlgorithmVersion != model.GRPCRunAlgorithmVersion ||
		m.Seed != math.MaxInt64 || m.SchemaDigest == "" || len(m.Operators) != len(grpcmutate.Operators) ||
		m.MaxTests != 100 || m.MaxRPCs != 1000 || m.DurationSec != 300 || m.RPS != 10 || m.ConfirmRuns != 3 ||
		m.RequestMessages != 1 || m.RequestBytes != 6 || finished.StartedAt == nil || finished.StartedAt.IsZero() || finished.FinishedAt == nil ||
		finished.CompletionReason != model.RunUserStopped {
		t.Fatal("retained run inputs or outcome changed", finished)
	}
	row, err := history.Get(context.Background(), "campaign", started.ID)
	if err != nil || !strings.Contains(string(row.Data), `"seed":"9223372036854775807"`) {
		t.Fatal("seed lost precision", err)
	}
	for _, private := range []string{"PRIVATE_", "target_url", "request_json", "metadata", "client_key", "payload_b64"} {
		if strings.Contains(string(row.Data), private) {
			t.Fatal("private replay data entered run history", private)
		}
	}
}

// A deadline is a configured end condition; a runtime shutdown is an interruption.
func TestRunDeadlineAndShutdownHaveDistinctOutcomes(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(map[bool]string{false: "duration", true: "shutdown"}[shutdown], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _, target, in := fixture(t)
				target.block, target.entered = true, make(chan struct{})
				in.DurationSec = 1
				started, err := s.Start(context.Background(), in)
				if err != nil {
					t.Fatal(err)
				}
				<-target.entered
				if shutdown {
					if err := s.Close(context.Background()); err != nil {
						t.Fatal(err)
					}
				} else {
					time.Sleep(2 * time.Second)
					synctest.Wait()
				}
				finished, err := s.Campaign(context.Background(), started.ID)
				wantStatus, wantReason := "FINISHED", model.RunDurationLimit
				if shutdown {
					wantStatus, wantReason = "STOPPED", model.RunRuntimeShutdown
				}
				if err != nil || finished.Status != wantStatus || finished.CompletionReason != wantReason || finished.FinishedAt == nil || target.calls.Load() != 1 {
					t.Fatal(finished, err, target.calls.Load())
				}
			})
		})
	}
}

// Pre-manifest history remains readable and does not gain invented provenance.
func TestLegacyCampaignHasUnknownRunInputs(t *testing.T) {
	s, h, _, _ := fixture(t)
	id := "20000000-0000-4000-8000-000000000001"
	data := json.RawMessage(`{"id":"` + id + `","status":"FINISHED","tests":1}`)
	if err := h.Save(context.Background(), model.GRPCObject{ID: id, Kind: "campaign", Status: "FINISHED", Data: data}); err != nil {
		t.Fatal(err)
	}
	c, err := s.Campaign(context.Background(), id)
	if err != nil || c.Run != nil || c.CompletionReason != "" || c.FinishedAt != nil {
		t.Fatal("legacy run history was guessed", c, err)
	}
}

func TestPreviousAlgorithmManifestRemainsReadable(t *testing.T) {
	s, history, target, _ := fixture(t)
	id := "20000000-0000-4000-8000-000000000002"
	data := json.RawMessage(`{"id":"` + id + `","status":"FINISHED","run":{"id":"` + id + `","config_version":1,"algorithm_version":"grpc-mutations/1","seed":"9223372036854775807"}}`)
	if err := history.Save(context.Background(), model.GRPCObject{ID: id, Kind: "campaign", Status: "FINISHED", Data: data}); err != nil {
		t.Fatal(err)
	}
	campaign, err := s.Campaign(context.Background(), id)
	if err != nil || campaign.Run == nil || campaign.Run.AlgorithmVersion != "grpc-mutations/1" || campaign.Run.Seed != math.MaxInt64 || target.calls.Load() != 0 {
		t.Fatal("historical algorithm was rejected or rewritten", campaign, err)
	}
	if model.GRPCRunAlgorithmVersion != "grpc-mutations/2" {
		t.Fatal("new scheduling needs a distinct algorithm version")
	}
}

// An uncertain startup write is finalized without ever issuing a target request.
func TestStartupWriteFailureDoesNotLeaveAnUnownedRunningCampaign(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(map[bool]string{false: "rejected", true: "acknowledgement-lost"}[committed], func(t *testing.T) {
			s, history, target, in := fixture(t)
			var id string
			s.history = &lifecycleHistory{memoryHistory: history, save: func(ctx context.Context, row model.GRPCObject) error {
				if row.Kind == "campaign" && row.Status == "RUNNING" {
					id = row.ID
					if committed {
						if err := history.Save(ctx, row); err != nil {
							return err
						}
					}
					return errors.New("startup acknowledgement unavailable")
				}
				return nil
			}}
			if _, err := s.Start(context.Background(), in); err == nil {
				t.Fatal("uncertain startup was accepted")
			}
			finished, err := s.Campaign(context.Background(), id)
			if err != nil || finished.Status != "FAILED" || finished.CompletionReason != model.RunStartupFailed || finished.Run == nil || target.calls.Load() != 0 {
				t.Fatal("startup left a live-looking row or issued RPCs", finished, err, target.calls.Load())
			}
		})
	}
}

type errorTarget struct {
	Replayer
	err error
}

func (r errorTarget) Replay(context.Context, *model.GRPCSchema, model.GRPCReplayInput) (*model.GRPCReplayResult, error) {
	return nil, r.err
}

// Per-RPC timeouts and response limits must not masquerade as run budget completion.
func TestReplayErrorsAreNotCampaignLimitReasons(t *testing.T) {
	for _, replayErr := range []error{context.DeadlineExceeded, model.ErrGRPCLimit} {
		t.Run(replayErr.Error(), func(t *testing.T) {
			s, _, target, in := fixture(t)
			s.replay = errorTarget{Replayer: target, err: replayErr}
			started, err := s.Start(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			finished := waitCampaign(t, s, started.ID)
			if finished.Status != "FAILED" || finished.CompletionReason != model.RunExecutionFailed || finished.CallsIssued != 1 {
				t.Fatal("replay error was presented as configured completion", finished)
			}
		})
	}
}
