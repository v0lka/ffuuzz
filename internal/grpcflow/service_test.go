package grpcflow

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
)

type memoryHistory struct {
	mu           sync.Mutex
	rows         map[string]model.GRPCObject
	failProgress bool
	runningSaves int
}

func (m *memoryHistory) Save(_ context.Context, o model.GRPCObject) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if o.Status == "RUNNING" {
		m.runningSaves++
		if m.failProgress && m.runningSaves > 1 {
			return model.ErrStorageLimit
		}
	}
	// Mirror the production transaction: only a new finding credits its parent.
	if _, exists := m.rows[o.ID]; !exists && o.Kind == "finding" {
		if parent, ok := m.rows[o.ParentID]; ok {
			var document map[string]any
			if err := json.Unmarshal(parent.Data, &document); err != nil {
				return err
			}
			count, _ := document["findings"].(float64)
			document["findings"] = count + 1
			parent.Data, _ = json.Marshal(document)
			m.rows[parent.ID] = parent
		}
	}
	o.Data = bytes.Clone(o.Data)
	m.rows[o.ID] = o
	return nil
}
func (m *memoryHistory) Get(_ context.Context, kind, id string) (*model.GRPCObject, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	if !ok || r.Kind != kind {
		return nil, nil
	}
	r.Data = bytes.Clone(r.Data)
	return &r, nil
}
func (m *memoryHistory) List(_ context.Context, kind, parent string, limit, offset int) ([]model.GRPCObject, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rows := []model.GRPCObject{}
	for _, r := range m.rows {
		if r.Kind == kind && (parent == "" || parent == r.ParentID) {
			r.Data = bytes.Clone(r.Data)
			rows = append(rows, r)
		}
	}
	if offset >= len(rows) {
		return nil, nil
	}
	return rows[offset:min(offset+limit, len(rows))], nil
}

type fixedSchema struct{ schema *model.GRPCSchema }

func (f fixedSchema) GetByID(_ context.Context, id string) (*model.GRPCSchema, error) {
	if id != f.schema.ID {
		return nil, nil
	}
	return f.schema, nil
}

type protocolTarget struct {
	calls   atomic.Int32
	block   bool
	entered chan struct{}
}

func (*protocolTarget) Check(context.Context, *model.GRPCSchema, model.GRPCReplayInput) error {
	return nil
}
func (*protocolTarget) Payloads(context.Context, *model.GRPCSchema, model.GRPCReplayInput) ([][]byte, error) {
	return [][]byte{{10, 4, 's', 'e', 'e', 'd'}}, nil
}
func (f *protocolTarget) Replay(ctx context.Context, _ *model.GRPCSchema, in model.GRPCReplayInput) (*model.GRPCReplayResult, error) {
	n := f.calls.Add(1)
	if f.entered != nil && n == 1 {
		close(f.entered)
	}
	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	data, _ := base64.StdEncoding.DecodeString(*in.PayloadB64)
	code := int32(0)
	if len(data) == 0 {
		code = 13
	}
	return &model.GRPCReplayResult{Exchange: model.GRPCExchange{StatusCode: code, Requests: []model.GRPCMessage{{Payload: data}}}, Stats: model.GRPCReplayStats{Attempts: 1, HeadersSent: 1, MessagesSent: 1, HeadersReceived: 1}}, nil
}
func fixture(t *testing.T) (*Service, *memoryHistory, *protocolTarget, model.GRPCCampaignInput) {
	t.Helper()
	schema, err := grpcschema.Compile(context.Background(), grpcschema.Input{Files: []grpcschema.Source{{Name: "flow.proto", Content: `syntax="proto3";package flow;message E{string text=1;}service S{rpc Call(E)returns(E);}`}}})
	if err != nil {
		t.Fatal(err)
	}
	history := &memoryHistory{rows: map[string]model.GRPCObject{}}
	target := &protocolTarget{}
	s := New(history, fixedSchema{schema}, target)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	in := model.GRPCCampaignInput{Request: model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: "http://127.0.0.1:1234", Method: "/flow.S/Call", RequestJSON: `{"text":"seed"}`, TLS: model.GRPCReplayTLS{ClientKeyPEM: "PRIVATE_KEY"}}, MaxTests: 1, MaxRPCs: 12, RPS: 1000, ConfirmRuns: 3, Operators: []string{"field_removal"}}
	return s, history, target, in
}
func waitCampaign(t *testing.T, s *Service, id string) *model.GRPCCampaign {
	t.Helper()
	until := time.Now().Add(3 * time.Second)
	for time.Now().Before(until) {
		r, err := s.Campaign(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if r.Status != "RUNNING" {
			return r
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("campaign did not finish")
	return nil
}

func TestCampaignConfirmsReproducesAndAccountsEveryRPC(t *testing.T) {
	s, history, target, in := fixture(t)
	r, err := s.Start(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	finished := waitCampaign(t, s, r.ID)
	if finished.Status != "FINISHED" || finished.CompletionReason != model.RunTestLimit || finished.CallsIssued != 12 || finished.Stats.Attempts != 12 || finished.Findings != 1 || target.calls.Load() != 12 {
		t.Fatal(finished, target.calls.Load())
	}
	rows, err := s.List(context.Background(), "finding", r.ID, 20, 0)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	var finding model.GRPCFinding
	if err := json.Unmarshal(rows[0].Data, &finding); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rows[0].Data), "PRIVATE_KEY") || !finding.Confirmed || finding.Runs != 3 || finding.Matched != 3 {
		t.Fatal("invalid evidence", finding)
	}
	ok, err := s.Reproduce(context.Background(), finding.ID, model.GRPCReplayTLS{})
	if err != nil || !ok || target.calls.Load() != 21 {
		t.Fatal(ok, err, target.calls.Load())
	}
	reproduced, err := s.Finding(context.Background(), finding.ID)
	if err != nil || reproduced.ReproductionCalls != 9 || reproduced.ReproductionStats.Attempts != 9 || reproduced.Reproduced == nil || !*reproduced.Reproduced {
		t.Fatal(reproduced, err)
	}
	stored, _ := history.Get(context.Background(), "campaign", r.ID)
	if bytes.Contains(stored.Data, []byte("_reserve")) {
		t.Fatal("terminal status retained quota reservation")
	}
}

func TestCampaignBudgetAndQuotaFailureNeverConfirmPartialEvidence(t *testing.T) {
	for _, quota := range []bool{false, true} {
		t.Run(map[bool]string{false: "budget", true: "storage"}[quota], func(t *testing.T) {
			s, history, target, in := fixture(t)
			in.MaxRPCs = 8
			history.failProgress = quota
			r, err := s.Start(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			finished := waitCampaign(t, s, r.ID)
			if quota {
				if finished.Status != "FAILED" || finished.CompletionReason != model.RunStorageLimit || finished.ErrorCode != "STORAGE_LIMIT" || target.calls.Load() != 1 {
					t.Fatal(finished, target.calls.Load())
				}
			} else if finished.Status != "FINISHED" || finished.CompletionReason != model.RunRequestLimit || finished.CallsIssued != 8 || target.calls.Load() != 8 {
				t.Fatal(finished, target.calls.Load())
			}
			if finished.Findings != 0 {
				t.Fatal("partial confirmation published")
			}
		})
	}
}

func TestCampaignStopShutdownAndIncompleteRecording(t *testing.T) {
	s, _, target, in := fixture(t)
	target.block = true
	target.entered = make(chan struct{})
	r, err := s.Start(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-target.entered:
	case <-time.After(time.Second):
		t.Fatal("campaign did not start")
	}
	if _, err := s.Stop(context.Background(), r.ID); err != nil {
		t.Fatal(err)
	}
	if finished := waitCampaign(t, s, r.ID); finished.Status != "STOPPED" || finished.Findings != 0 {
		t.Fatal(finished)
	}
	record, err := s.Record(context.Background(), in.Request.TargetURL, &model.GRPCReplayResult{FailureCode: "INPUT_INTERRUPTED", Exchange: model.GRPCExchange{SchemaID: in.Request.SchemaID, Method: in.Request.Method}})
	if err != nil || !record.Incomplete {
		t.Fatal(record, err)
	}
	in.RecordingID = record.ID
	if err := s.Check(context.Background(), in); !errors.Is(err, model.ErrGRPCInput) {
		t.Fatal("incomplete recording accepted", err)
	}
	if _, err := s.Campaign(context.Background(), "00000000-0000-0000-0000-000000000000"); !errors.Is(err, model.ErrGRPCNotFound) {
		t.Fatal(err)
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	in.RecordingID = ""
	if _, err := s.Start(context.Background(), in); !errors.Is(err, model.ErrGRPCUnavailable) {
		t.Fatal("work accepted after shutdown", err)
	}
}
