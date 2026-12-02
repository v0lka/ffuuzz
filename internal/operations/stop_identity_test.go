package operations

import (
	"context"
	"ffuuzz/internal/model"
	"sync"
	"testing"
	"time"
)

type multiRunControls struct {
	mu   sync.Mutex
	rows map[string]model.RunControl
}

func (c *multiRunControls) Request(_ context.Context, k, res, run string) (*model.RunControl, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.rows[run]
	if !ok || r.Kind != k || r.ResourceID != res {
		return nil, nil
	}
	r.Requested = true
	c.rows[run] = r
	return &r, nil
}
func (c *multiRunControls) Get(_ context.Context, id string) (*model.RunControl, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.rows {
		if r.ID == id {
			return &r, nil
		}
	}
	return nil, nil
}
func (c *multiRunControls) ForRun(_ context.Context, k, res, run string) (*model.RunControl, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.rows[run]
	if !ok || r.Kind != k || r.ResourceID != res {
		return nil, nil
	}
	return &r, nil
}
func (c *multiRunControls) Pending(context.Context) ([]model.RunControl, error) { return nil, nil }

// Exercise the actual command service and ledger, replacing only the persistence ports.
func TestStopRunIdentityIndependentOfRequestKeys(t *testing.T) {
	const resource = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const runA = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	const runB = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	controls := &multiRunControls{rows: map[string]model.RunControl{
		runA: {ID: "11111111-1111-4111-8111-111111111111", Kind: "http", ResourceID: resource, RunID: runA, CreatedAt: time.Now().UTC()},
		runB: {ID: "22222222-2222-4222-8222-222222222222", Kind: "http", ResourceID: resource, RunID: runB, CreatedAt: time.Now().UTC()}}}
	ledger := NewMemoryLedger()
	s := NewEphemeral(Config{Ledger: ledger, RunControls: controls, CancelRun: func(model.RunControl) {}})
	defer func() {
		if err := s.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	in := CampaignAction{CampaignID: resource, RunID: runA, RequestKey: "review-same-key"}
	first, err := s.SubmitCampaignStop(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := s.SubmitCampaignStop(context.Background(), in)
	if err != nil || first.ID != repeated.ID {
		t.Fatal("same-run idempotence failed")
	}
	in.RunID = runB
	second, err := s.SubmitCampaignStop(context.Background(), in)
	if err != nil || second.RunID != runB || second.ID == first.ID {
		t.Fatal("explicit second run did not get its own stop receipt", err)
	}
	spec, _ := newOperation("review-same-key", "stop_campaign", CampaignAction{CampaignID: resource, RunID: runA, RequestKey: "review-same-key"})
	saved, err := ledger.Lookup(context.Background(), spec.KeyHash)
	if err != nil || saved != nil {
		t.Fatal("stop unexpectedly claimed key", err)
	}
	other, _ := newOperation("review-same-key", "start_campaign", CampaignAction{CampaignID: resource, RequestKey: "review-same-key"})
	if _, _, err = ledger.Claim(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	_, err = s.SubmitCampaignStop(context.Background(), CampaignAction{CampaignID: resource, RunID: runA, RequestKey: "review-same-key"})
	if err != nil {
		t.Fatal("unrelated request key changed a run stop retry", err)
	}
	again, err := s.SubmitCampaignStop(context.Background(), CampaignAction{CampaignID: resource, RunID: runA})
	if err != nil || again.ID != first.ID {
		t.Fatal("keyless retry changed stop identity", again, err)
	}
	t.Log("stop receipts remain stable by run, independently of unrelated keyed commands")
}
