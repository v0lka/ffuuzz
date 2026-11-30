package operations

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/model"
)

type commandCampaignStore struct {
	CampaignStore
	status  model.CampaignStatus
	current *model.CampaignStatus
}

func (s commandCampaignStore) GetByID(ctx context.Context, id string) (*model.Campaign, error) {
	c, err := (actionCampaignStore{}).GetByID(ctx, id)
	c.Status = s.status
	if s.current != nil {
		c.Status = *s.current
	}
	return c, err
}

type commandRunner struct {
	started, stopped int
	err              error
	transition       func(model.CampaignStatus)
}

func (r *commandRunner) StartCampaign(context.Context, *model.Campaign) error {
	r.started++
	if r.err == nil && r.transition != nil {
		r.transition(model.CampaignRunning)
	}
	return r.err
}
func (r *commandRunner) StopCampaign(context.Context, string) error {
	r.stopped++
	if r.err == nil && r.transition != nil {
		r.transition(model.CampaignStopping)
	}
	return r.err
}

func TestCampaignCommandLifecycleContracts(t *testing.T) {
	states := []struct {
		status      model.CampaignStatus
		start, stop string
	}{
		{model.CampaignCreated, "", "NOT_RUNNING"},
		{model.CampaignStarting, "ALREADY_RUNNING", ""},
		{model.CampaignRunning, "ALREADY_RUNNING", ""},
		{model.CampaignStopping, "INVALID_STATE", "NOT_RUNNING"},
		{model.CampaignStopped, "", "NOT_RUNNING"},
		{model.CampaignFinished, "", "NOT_RUNNING"},
		{model.CampaignFailed, "", "NOT_RUNNING"},
		{"UNKNOWN", "INVALID_STATE", "NOT_RUNNING"},
	}
	for _, state := range states {
		for _, start := range []bool{true, false} {
			action := "stop"
			code, target := state.stop, model.CampaignStopping
			if start {
				action, code, target = "start", state.start, model.CampaignRunning
			}
			t.Run(string(state.status)+"/"+action, func(t *testing.T) {
				current := state.status
				runner := &commandRunner{transition: func(status model.CampaignStatus) { current = status }}
				s := NewEphemeral(Config{Campaigns: commandCampaignStore{current: &current}, Runner: runner})
				defer func() { _ = s.Close(context.Background()) }()
				command := s.SubmitCampaignStop
				if start {
					command = s.SubmitCampaignStart
				}
				receipt, err := command(context.Background(), CampaignAction{CampaignID: canonicalCampaignID, RequestKey: action})
				if err != nil {
					t.Fatal(err)
				}
				done := awaitGRPCOperation(t, s, receipt.ID)
				if code != "" {
					if done.Status != "FAILED" || done.ErrorCode != code || runner.started+runner.stopped != 0 {
						t.Fatal("invalid state reached the runner", done, runner)
					}
				} else if done.Status != "COMPLETED" || current != target || runner.started+runner.stopped != 1 {
					t.Fatal("valid command contract changed", done, current, runner)
				}
			})
		}
	}
}

// Resource-limit mapping belongs to start; stop keeps its original runner error.
func TestCampaignCommandRunnerErrors(t *testing.T) {
	for _, start := range []bool{true, false} {
		status := model.CampaignRunning
		if start {
			status = model.CampaignCreated
		}
		s := NewEphemeral(Config{Campaigns: commandCampaignStore{status: status}, Runner: &commandRunner{err: model.ErrResourceLimit}})
		command := s.stopCampaign
		if start {
			command = s.startCampaign
		}
		err := command(context.Background(), canonicalCampaignID)
		if start && PublicError(err).Code != "RESOURCE_LIMIT" || !start && !errors.Is(err, model.ErrResourceLimit) {
			t.Fatal("runner error contract changed", start, err)
		}
		_ = s.Close(context.Background())
	}
}

func TestCampaignStartWithoutRecordingsReportsPublicError(t *testing.T) {
	s := NewEphemeral(Config{Campaigns: commandCampaignStore{status: model.CampaignCreated}, Runner: &commandRunner{err: model.ErrNoCampaignRecordings}})
	defer func() { _ = s.Close(context.Background()) }()
	err := s.startCampaign(context.Background(), canonicalCampaignID)
	if err == nil || PublicError(err).Code != "NO_RECORDINGS" || PublicError(err).Kind != KindUnprocessable {
		t.Fatalf("empty selection startup error: %v", err)
	}
}
