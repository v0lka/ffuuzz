package operations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

const grpcStopCampaignID = "abcdefab-cdef-4abc-8def-abcdefabcdef"

// Count journal creation separately from cancellation's fixed-size control row.
type grpcStopLedger struct {
	*MemoryLedger
	lookups     atomic.Int32
	claims      atomic.Int32
	updates     atomic.Int32
	created     atomic.Int32
	unavailable atomic.Bool
}

func (l *grpcStopLedger) Lookup(ctx context.Context, key string) (*Operation, error) {
	l.lookups.Add(1)
	if l.unavailable.Load() {
		return nil, errors.New("ledger unavailable")
	}
	return l.MemoryLedger.Lookup(ctx, key)
}
func (l *grpcStopLedger) Claim(ctx context.Context, o Operation) (*Operation, bool, error) {
	l.claims.Add(1)
	r, fresh, err := l.MemoryLedger.Claim(ctx, o)
	if fresh {
		l.created.Add(1)
	}
	return r, fresh, err
}
func (l *grpcStopLedger) Update(ctx context.Context, o Operation) error {
	l.updates.Add(1)
	return l.MemoryLedger.Update(ctx, o)
}
func newGRPCStopLedger() *grpcStopLedger { return &grpcStopLedger{MemoryLedger: NewMemoryLedger()} }

type grpcStopControls struct {
	*reservedRunControls
	requests atomic.Int32
	fail     atomic.Bool
	lostAck  atomic.Bool
}

func (c *grpcStopControls) Request(ctx context.Context, k, res, run string) (*model.RunControl, error) {
	c.requests.Add(1)
	if c.fail.Load() {
		return nil, errors.New("control storage unavailable")
	}
	r, err := c.reservedRunControls.Request(ctx, k, res, run)
	if err == nil && c.lostAck.Swap(false) {
		return nil, errors.New("control acknowledgement lost")
	}
	return r, err
}
func newGRPCStopControls() *grpcStopControls {
	return &grpcStopControls{reservedRunControls: &reservedRunControls{row: model.RunControl{ID: "11111111-1111-4111-8111-111111111111", Kind: "grpc", ResourceID: grpcStopCampaignID, RunID: grpcStopCampaignID, CreatedAt: time.Now().UTC()}}}
}

type grpcStopFlow struct {
	GRPCFlow
	calls atomic.Int32
	id    chan string
}

func (f *grpcStopFlow) Stop(_ context.Context, id string) (*model.GRPCCampaign, error) {
	f.calls.Add(1)
	if f.id != nil {
		f.id <- id
	}
	return &model.GRPCCampaign{ID: id, Status: "STOPPED"}, nil
}

func TestGRPCStopPreservesLegacyEncodingAndHistoricalReceipt(t *testing.T) {
	for _, tls := range []model.GRPCReplayTLS{{}, {RootCAPEM: "PRIVATE_ROOT", ClientCertPEM: "PRIVATE_CERT", ClientKeyPEM: "PRIVATE_KEY"}} {
		for _, status := range []string{"QUEUED", "RUNNING", "COMPLETED", "FAILED", "INTERRUPTED"} {
			t.Run(fmt.Sprintf("%s/tls=%t", status, tls.RootCAPEM != ""), func(t *testing.T) {
				rawID := "{" + strings.ToUpper(grpcStopCampaignID) + "}"
				legacy := GRPCIDAction{RequestKey: "historical", ID: rawID, TLS: tls}
				input := GRPCStopAction(legacy)
				oldJSON, _ := json.Marshal(legacy)
				newJSON, _ := json.Marshal(input)
				if !bytes.Equal(oldJSON, newJSON) {
					t.Fatalf("historical JSON changed:\n%s\n%s", oldJSON, newJSON)
				}
				if tls.RootCAPEM == "" && !strings.Contains(string(newJSON), `"tls":{}`) {
					t.Fatal("zero TLS disappeared from fingerprint")
				}
				spec, err := newOperation(legacy.RequestKey, "stop_grpc_campaign", legacy)
				if err != nil {
					t.Fatal(err)
				}
				spec.Status = status
				spec.ResourceID = grpcStopCampaignID
				spec.ErrorCode = "HISTORICAL_ERROR"
				spec.Result = json.RawMessage(`{"historical":true}`)
				ledger := newGRPCStopLedger()
				if _, _, err = ledger.MemoryLedger.Claim(context.Background(), spec); err != nil {
					t.Fatal(err)
				}
				controls := newGRPCStopControls()
				var canceled atomic.Int32
				service := NewEphemeral(Config{Ledger: ledger, RunControls: controls, CancelRun: func(model.RunControl) { canceled.Add(1) }})
				defer func() { _ = service.Close(context.Background()) }()
				got, err := service.StopGRPCCampaign(context.Background(), input)
				if err != nil || !reflect.DeepEqual(got, &spec) {
					t.Fatalf("historical receipt changed: got=%+v err=%v", got, err)
				}
				if controls.requests.Load() != 0 || canceled.Load() != 0 || ledger.claims.Load() != 0 || ledger.updates.Load() != 0 {
					t.Fatal("retrieving history caused new work")
				}
				// Same key with another UUID spelling was historically a conflict; keep it.
				input.ID = grpcStopCampaignID
				if _, err = service.StopGRPCCampaign(context.Background(), input); PublicError(err).Code != "IDEMPOTENCY_CONFLICT" {
					t.Fatal("raw identity was rewritten before lookup", err)
				}
				input.ID = "invalid"
				if _, err = service.StopGRPCCampaign(context.Background(), input); PublicError(err).Code != "IDEMPOTENCY_CONFLICT" {
					t.Fatal("ID validation masked historical conflict", err)
				}
				if controls.requests.Load() != 0 {
					t.Fatal("conflict reached cancellation")
				}
			})
		}
	}
}

func TestGRPCStopReservedIdentityWithoutJournal(t *testing.T) {
	ledger := newGRPCStopLedger()
	controls := newGRPCStopControls()
	flow := &grpcStopFlow{}
	var canceled atomic.Int32
	service := NewEphemeral(Config{Ledger: ledger, RunControls: controls, CancelRun: func(model.RunControl) { canceled.Add(1) }, GRPCFlow: flow})
	defer func() { _ = service.Close(context.Background()) }()
	ledger.unavailable.Store(true) // Keyless Stop must not need the ordinary ledger.
	spelling := []string{grpcStopCampaignID, strings.ToUpper(grpcStopCampaignID), "{" + grpcStopCampaignID + "}", strings.ReplaceAll(grpcStopCampaignID, "-", "")}
	ids := make(chan string, 12)
	failures := make(chan error, 12)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Go(func() {
			o, err := service.StopGRPCCampaign(context.Background(), GRPCStopAction{ID: spelling[i%len(spelling)]})
			if err != nil {
				failures <- err
				return
			}
			ids <- o.ID
			if o.ResourceID != grpcStopCampaignID || o.RunID != grpcStopCampaignID || o.Status != "COMPLETED" {
				failures <- errors.New("wrong canonical stop receipt")
			}
		})
	}
	wg.Wait()
	close(ids)
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	for id := range ids {
		if id != controls.row.ID {
			t.Error("same run got different stop identity", id)
		}
	}
	if ledger.lookups.Load() != 0 || ledger.claims.Load() != 0 || ledger.updates.Load() != 0 || flow.calls.Load() != 0 {
		t.Fatal("reserved Stop used journal or legacy runner")
	}
	controls.mu.Lock()
	controls.row.Closed = true
	controls.mu.Unlock()
	before := canceled.Load()
	for _, key := range []string{"", "unused-key", "another-key", strings.Repeat("x", 128)} {
		// Provided keys retain the old ledger lookup semantics, even for terminal runs.
		ledger.unavailable.Store(false)
		o, err := service.StopGRPCCampaign(context.Background(), GRPCStopAction{RequestKey: key, ID: strings.ToUpper(grpcStopCampaignID)})
		if err != nil || o.ID != controls.row.ID {
			t.Fatal(o, err)
		}
	}
	if canceled.Load() != before || ledger.claims.Load() != 0 || ledger.updates.Load() != 0 {
		t.Fatal("terminal retry dispatched work or appended a journal receipt")
	}
}

func TestGRPCStopValidationPrecedence(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			ledger := newGRPCStopLedger()
			controls := newGRPCStopControls()
			flow := &grpcStopFlow{}
			cfg := Config{Ledger: ledger, GRPCFlow: flow}
			if enabled {
				cfg.RunControls = controls
				cfg.CancelRun = func(model.RunControl) {}
			}
			service := NewEphemeral(cfg)
			defer func() { _ = service.Close(context.Background()) }()
			cases := []struct{ key, id, code string }{
				{strings.Repeat("x", 129), "invalid", "INVALID_REQUEST_KEY"},
				{strings.Repeat("x", 129), grpcStopCampaignID, "INVALID_REQUEST_KEY"},
				{"new-key", "invalid", "INVALID_ID"},
			}
			if enabled {
				cases = append(cases, struct{ key, id, code string }{"", "invalid", "INVALID_ID"})
			} else {
				cases = append(cases, struct{ key, id, code string }{"", "invalid", "INVALID_REQUEST_KEY"}, struct{ key, id, code string }{"", grpcStopCampaignID, "INVALID_REQUEST_KEY"})
			}
			for _, tc := range cases {
				if _, err := service.StopGRPCCampaign(context.Background(), GRPCStopAction{RequestKey: tc.key, ID: tc.id}); PublicError(err).Code != tc.code {
					t.Fatalf("key bytes %d id=%s expected=%s got=%v", len(tc.key), tc.id, tc.code, err)
				}
			}
			if flow.calls.Load() != 0 || controls.requests.Load() != 0 || ledger.claims.Load() != 0 {
				t.Fatal("invalid input reached a runner or write")
			}
		})
	}
}

func TestGRPCStopLegacyFallbackSurvivesRetryAndRestart(t *testing.T) {
	ledger := newGRPCStopLedger()
	flow := &grpcStopFlow{id: make(chan string, 1)}
	service := NewEphemeral(Config{Ledger: ledger, GRPCFlow: flow})
	in := GRPCStopAction{RequestKey: "legacy-fallback", ID: strings.ToUpper(grpcStopCampaignID), TLS: model.GRPCReplayTLS{RootCAPEM: "unused-root"}}
	receipts := make(chan *Operation, 8)
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			o, err := service.StopGRPCCampaign(context.Background(), in)
			if err != nil {
				errs <- err
				return
			}
			receipts <- o
		})
	}
	wg.Wait()
	close(receipts)
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	id := ""
	for o := range receipts {
		if id == "" {
			id = o.ID
		}
		if o.ID != id {
			t.Error("duplicate keyed stop", o)
		}
	}
	done := awaitGRPCOperation(t, service, id)
	if done.Status != "COMPLETED" || done.ResourceID != grpcStopCampaignID || flow.calls.Load() != 1 || <-flow.id != grpcStopCampaignID || ledger.created.Load() != 1 {
		t.Fatal("fallback identity or duplicate execution", done, flow.calls.Load(), ledger.created.Load())
	}
	if err := service.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	restarted := NewEphemeral(Config{Ledger: ledger})
	defer func() { _ = restarted.Close(context.Background()) }()
	got, err := restarted.StopGRPCCampaign(context.Background(), in)
	if err != nil || !reflect.DeepEqual(got, done) {
		t.Fatal("restart lost original result", got, err)
	}
	in.TLS.RootCAPEM = "different-unused-root"
	if _, err = restarted.StopGRPCCampaign(context.Background(), in); PublicError(err).Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatal("legacy TLS fingerprint no longer checked", err)
	}
}

func TestGRPCStopControlFailureAndLostAcknowledgement(t *testing.T) {
	ledger := newGRPCStopLedger()
	controls := newGRPCStopControls()
	notified := make(chan model.RunControl, 8)
	service := NewEphemeral(Config{Ledger: ledger, RunControls: controls, CancelRun: func(r model.RunControl) {
		select {
		case notified <- r:
		default:
		}
	}})
	defer func() { _ = service.Close(context.Background()) }()
	controls.fail.Store(true)
	if o, err := service.StopGRPCCampaign(context.Background(), GRPCStopAction{ID: grpcStopCampaignID}); err == nil || o != nil {
		t.Fatal("failed control write was accepted", o, err)
	}
	controls.fail.Store(false)
	controls.lostAck.Store(true)
	if o, err := service.StopGRPCCampaign(context.Background(), GRPCStopAction{ID: grpcStopCampaignID}); err == nil || o != nil {
		t.Fatal("unknown control write was falsely confirmed", o, err)
	}
	// Reconciliation only redelivers the saved cancellation, never starts replay.
	select {
	case r := <-notified:
		if r.ID != controls.row.ID {
			t.Fatal(r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("committed unknown stop was not reconciled")
	}
	got, err := service.StopGRPCCampaign(context.Background(), GRPCStopAction{ID: grpcStopCampaignID})
	if err != nil || got.ID != controls.row.ID || ledger.claims.Load() != 0 || ledger.lookups.Load() != 0 {
		t.Fatal(got, err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	before := controls.requests.Load()
	if _, err = service.StopGRPCCampaign(canceled, GRPCStopAction{ID: grpcStopCampaignID}); !errors.Is(err, context.Canceled) || controls.requests.Load() != before {
		t.Fatal("cancelled request reached control write", err)
	}
	if err = service.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	restarted := NewEphemeral(Config{Ledger: ledger, RunControls: controls, CancelRun: func(model.RunControl) {}})
	defer func() { _ = restarted.Close(context.Background()) }()
	again, err := restarted.StopGRPCCampaign(context.Background(), GRPCStopAction{ID: grpcStopCampaignID})
	if err != nil || again.ID != got.ID {
		t.Fatal("saved control receipt changed after service restart", again, err)
	}
}

func TestGRPCStopEmptyKeyMatchesOmission(t *testing.T) {
	var omitted, explicit GRPCStopAction
	if err := json.Unmarshal([]byte(`{"id":"`+grpcStopCampaignID+`"}`), &omitted); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"id":"`+grpcStopCampaignID+`","request_key":""}`), &explicit); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(omitted, explicit) {
		t.Fatal("optional string no longer equates omission with explicit empty")
	}
	ledger := newGRPCStopLedger()
	ledger.unavailable.Store(true)
	controls := newGRPCStopControls()
	service := NewEphemeral(Config{Ledger: ledger, RunControls: controls, CancelRun: func(model.RunControl) {}})
	defer func() { _ = service.Close(context.Background()) }()
	first, err := service.StopGRPCCampaign(context.Background(), omitted)
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.StopGRPCCampaign(context.Background(), explicit)
	if err != nil || first.ID != second.ID {
		t.Fatal("empty and absent key do not address the same reserved Stop", second, err)
	}
	if ledger.lookups.Load() != 0 || ledger.claims.Load() != 0 {
		t.Fatal("keyless Stop depended on ordinary journal")
	}
}
