package engine

import (
	"context"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type selectedSeedLoader struct{ ids []string }

func (l *selectedSeedLoader) OpenSource(_ context.Context, ids []string, visit func(model.RecordingSession) error) (corpus.Source, error) {
	l.ids = append([]string(nil), ids...)
	session := model.RecordingSession{ID: ids[0], Kind: model.RecordingIndependent,
		Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/accepted"}}}}
	if err := visit(session); err != nil {
		return nil, err
	}
	return corpus.MemorySource{Sessions: []model.RecordingSession{session}}, nil
}

// Run preparation uses the frozen selection and owns its effective configuration.
func TestPreparedRunDoesNotReloadMutableCampaignSelection(t *testing.T) {
	original := &model.Campaign{ID: "campaign", RecordingIDs: []string{"accepted"}}
	accepted, run, err := prepareCampaignRun(original)
	if err != nil {
		t.Fatal(err)
	}
	original.RecordingIDs[0] = "later-edit"
	original.Config.Limits.Workers = 80
	loader := &selectedSeedLoader{}
	e := NewEngine(nil, nil, nil, loader, "", zerolog.Nop())
	prepared, err := e.prepareRunInputs(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = prepared.source.Close() }()
	if !reflect.DeepEqual(loader.ids, []string{"accepted"}) || run.Config.Limits.Workers != 4 || accepted.Config.Limits.Workers != 4 {
		t.Fatal("accepted inputs changed", loader.ids, run.Config.Limits)
	}
}

type isolatedExecutor struct {
	timeout time.Duration
	calls   int
}

func (r *isolatedExecutor) ReplayIsolatedSession(_ context.Context, s model.RecordingSession, _ string, budget time.Duration, _ []model.ResponseExtractionRule) ([]model.ExchangeResult, error) {
	r.calls++
	r.timeout = budget
	return []model.ExchangeResult{{Exchange: s.Entries[0], RequestSent: true, StatusCode: 200}}, nil
}

// Observation accepts a data-only executor without any concrete HTTP client or worker context.
func TestWorkerObservationUsesSessionExecutorPort(t *testing.T) {
	executor := &isolatedExecutor{}
	observer := &caseObserver{replayer: executor, feedback: &caseFeedback{}, logger: zerolog.Nop()}
	session := model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/"}}}}
	observed := observer.observeCase(context.Background(), &preparedCase{session: session, timeout: time.Second})
	if observed.err != nil || observed.failed || executor.calls != 1 || executor.timeout != time.Second {
		t.Fatal(observed, executor)
	}
}
