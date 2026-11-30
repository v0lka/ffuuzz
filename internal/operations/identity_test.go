package operations

import (
	"context"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

type canonicalCampaignStore struct {
	CampaignStore
	status model.CampaignStatus
}

func (s canonicalCampaignStore) GetByID(ctx context.Context, id string) (*model.Campaign, error) {
	if id != canonicalCampaignID {
		return nil, nil
	}
	c, err := (actionCampaignStore{}).GetByID(ctx, id)
	c.ID, c.Status = id, s.status
	return c, err
}

type canonicalRunner struct {
	identity string
}

func (r *canonicalRunner) StopCampaign(_ context.Context, id string) error {
	r.identity = id
	return nil
}
func (r *canonicalRunner) StartCampaign(_ context.Context, c *model.Campaign) error {
	r.identity = c.ID
	return nil
}

const canonicalCampaignID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"

// Storage, preparation and runtime cancellation must agree on UUID identity.
func TestCampaignCommandsNormalizeUUIDAliases(t *testing.T) {
	for _, alias := range []string{strings.ToUpper(canonicalCampaignID), "urn:uuid:" + canonicalCampaignID, "{" + canonicalCampaignID + "}", strings.ReplaceAll(canonicalCampaignID, "-", "")} {
		for _, start := range []bool{false, true} {
			t.Run(alias+map[bool]string{false: "/stop", true: "/start"}[start], func(t *testing.T) {
				status := model.CampaignRunning
				if start {
					status = model.CampaignCreated
				}
				runner := &canonicalRunner{}
				s := NewEphemeral(Config{Campaigns: canonicalCampaignStore{status: status}, Runner: runner})
				defer func() { _ = s.Close(context.Background()) }()
				command := s.stopCampaign
				if start {
					command = s.startCampaign
				}
				if err := command(context.Background(), alias); err != nil || runner.identity != canonicalCampaignID {
					t.Fatal("UUID alias addressed a different resource", runner.identity, err)
				}
			})
		}
	}
}

// A stored canonical job ID also identifies the live batch cancellation handle.
func TestBatchCancellationNormalizesUUIDAlias(t *testing.T) {
	store := &lifecycleBatchStore{job: model.AnalysisJob{ID: canonicalCampaignID, Status: "running"}}
	s := NewEphemeral(Config{BatchJobs: store})
	defer func() { _ = s.Close(context.Background()) }()
	started, canceled := make(chan struct{}), make(chan struct{})
	if err := s.Tasks.Start("analysis_batch", canonicalCampaignID, 1, time.Now().Add(time.Minute), func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		close(canceled)
	}); err != nil {
		t.Fatal(err)
	}
	waitBatchSignal(t, started)
	if _, err := s.CancelAnalysisBatch(context.Background(), strings.ToUpper(canonicalCampaignID)); err != nil {
		t.Fatal(err)
	}
	waitBatchSignal(t, canceled)
}

// Polling a receipt uses the same identity rules as commands targeting its resource.
func TestOperationLookupNormalizesUUIDAlias(t *testing.T) {
	ledger := NewMemoryLedger()
	if _, _, err := ledger.Claim(context.Background(), Operation{ID: canonicalCampaignID, KeyHash: "identity", Kind: "test", Status: "COMPLETED"}); err != nil {
		t.Fatal(err)
	}
	s := NewEphemeral(Config{Ledger: ledger})
	defer func() { _ = s.Close(context.Background()) }()
	if receipt, err := s.Operation(context.Background(), strings.ToUpper(canonicalCampaignID)); err != nil || receipt.ID != canonicalCampaignID {
		t.Fatal("receipt alias lost the accepted operation", receipt, err)
	}
}

// Observation normalizes before querying an active job and returns its canonical ID.
func TestProgressNormalizesUUIDAlias(t *testing.T) {
	s, store, in := progressService(t)
	store.c.Status = model.CampaignFinished
	in.ID = strings.ToUpper(in.ID)
	result, err := s.WatchProgress(context.Background(), in, nil)
	if err != nil || result.Snapshot.ID != store.c.ID || !result.Snapshot.Terminal {
		t.Fatal("progress alias lost the accepted work", result, err)
	}
}
