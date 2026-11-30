package triage

import (
	"context"
	"encoding/base64"
	"math/rand"
	"net/http"
	"testing"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/stateful"
	"github.com/rs/zerolog"
)

func sequenceCheckFixture(t *testing.T) (model.RecordingSession, model.RecordingSession, *model.SequenceCriterion) {
	t.Helper()
	control := model.RecordingSession{Entries: []model.Exchange{
		{RequestID: "repeated-id", Request: model.RequestData{Method: "POST", Path: "/users"}, Response: model.ResponseData{Status: 201, Headers: http.Header{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"id":42}`))}},
		{RequestID: "repeated-id", Request: model.RequestData{Method: "DELETE", Path: "/users/42"}},
	}}
	var err error
	control.Entries, _, err = stateful.Prepare(context.Background(), control.Entries, "triage-sequence")
	if err != nil {
		t.Fatal(err)
	}
	r := (&mutate.SeqMutator{EnabledOps: []string{"replay_cleanup"}, DependencyInference: true}).Mutate(control.Entries, rand.New(rand.NewSource(1)), 1)
	if r.Status != mutate.MutationApplied {
		t.Fatal(r.Reason)
	}
	r.Sequence.ControlIndex = 1
	candidate := control
	candidate.Entries = r.Exchanges
	return control, candidate, r.Sequence
}

// All three controlled confirmers use the correct occurrence and independent control index.
func TestSequenceControlledConfirmation(t *testing.T) {
	for _, criterion := range []string{"server_error", "timeout", "formal"} {
		for _, condition := range []string{"confirmed", "unhealthy_control", "wrong_occurrence", "wrong_budget", "wrong_rule", "unwritten", "half_of_four"} {
			t.Run(criterion+"/"+condition, func(t *testing.T) {
				control, candidate, proof := sequenceCheckFixture(t)
				runs := 3
				if condition == "half_of_four" {
					runs = 4
				}
				calls := 0
				contexts := make(map[*replayer.WorkerContext]bool)
				rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, wc *replayer.WorkerContext, _ []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
					calls++
					if contexts[wc] || len(wc.Variables) != 0 {
						t.Fatal("control reused candidate state")
					}
					contexts[wc] = true
					wc.Variables["dirty"] = "yes"
					isCandidate := len(s.Entries) == 3
					results := make([]replayer.ExchangeResult, len(s.Entries))
					for i, ex := range s.Entries {
						results[i] = replayer.ExchangeResult{Exchange: ex, StatusCode: 204, RequestSent: true, TimeoutMs: 100, DurationMs: 1}
					}
					r := &results[len(results)-1]
					matches := isCandidate && (condition != "half_of_four" || calls <= 6)
					if matches {
						switch criterion {
						case "server_error":
							r.StatusCode = 500
						case "formal":
							r.StatusCode = 422
						case "timeout":
							r.StatusCode = 0
							r.Err = context.DeadlineExceeded
							r.FailurePhase = replayer.PhaseResponseHeaders
						}
					}
					if !isCandidate && condition == "unhealthy_control" && calls == 9 {
						r.Err = context.DeadlineExceeded
						r.FailurePhase = replayer.PhaseResponseHeaders
					}
					if isCandidate {
						switch condition {
						case "wrong_occurrence":
							r.Exchange = model.CloneExchange(r.Exchange)
							r.Exchange.ReplayState.Step = "unrelated-step"
						case "wrong_budget":
							r.TimeoutMs = 200
						case "wrong_rule":
							switch criterion {
							case "timeout":
								r.FailurePhase = replayer.PhaseResponseBody
							case "server_error":
								r.StatusCode = 503
							default:
								r.StatusCode = 204
							}
						case "unwritten":
							r.RequestSent = false
						}
					}
					return results, nil
				}}
				var ok bool
				var err error
				switch criterion {
				case "server_error":
					ok, _, err = NewTriager().ConfirmServerError(context.Background(), ServerErrorCheck{Candidate: candidate, Control: control, ExchangeIndex: 2, Sequence: proof, HTTPStatus: 500, Timeout: 100 * time.Millisecond, Runs: runs}, rep, zerolog.Nop())
				case "timeout":
					ok, _, err = NewTriager().ConfirmTimeout(context.Background(), TimeoutCheck{Candidate: candidate, Control: control, ExchangeIndex: 2, Sequence: proof, Phase: replayer.PhaseResponseHeaders, Timeout: 100 * time.Millisecond, Runs: runs}, rep, zerolog.Nop())
				case "formal":
					cfg := model.AnomalyConfig{DetectStatusCodeChanges: true}
					healthy := replayer.ExchangeResult{Exchange: control.Entries[1], StatusCode: 204, RequestSent: true}
					baseline := anomaly.LiveBaseline([]replayer.ExchangeResult{healthy, healthy, healthy}, control.Entries[1].Request, "")
					hits := anomaly.NewMultiDetector(cfg, zerolog.Nop()).Detect(candidate.Entries[2], replayer.ExchangeResult{Exchange: candidate.Entries[2], StatusCode: 422, RequestSent: true}, baseline, cfg)
					if len(hits) != 1 {
						t.Fatal("formal fixture did not produce its rule")
					}
					ok, _, err = NewTriager().ConfirmFormal(context.Background(), FormalCheck{Candidate: candidate, Control: control, ExchangeIndex: 2, Sequence: proof, Type: model.FindingStatusCodeChange, RuleID: hits[0].Details.RuleID, Config: cfg, Timeout: 100 * time.Millisecond, Runs: runs}, rep, zerolog.Nop())
				}
				if err != nil || ok != (condition == "confirmed") || calls != runs*3 {
					t.Fatalf("sequence proof: confirmed=%v calls=%d err=%v", ok, calls, err)
				}
			})
		}
	}
}

// Legacy checks remain strict; an unrelated wire edit cannot use the sequence exception.
func TestSequenceProofRequiredAndMinimizationExplicit(t *testing.T) {
	control, candidate, proof := sequenceCheckFixture(t)
	c := ServerErrorCheck{Candidate: candidate, Control: control, ExchangeIndex: 2, HTTPStatus: 500, Timeout: time.Second}
	if _, _, err := NewTriager().ConfirmServerError(context.Background(), c, nil, zerolog.Nop()); err == nil {
		t.Fatal("legacy check accepted different sequence prefixes")
	}
	c.Sequence = proof
	c.Candidate.Entries[2].Request.Query = "other=mutation"
	if _, _, err := NewTriager().ConfirmServerError(context.Background(), c, nil, zerolog.Nop()); err == nil {
		t.Fatal("sequence exception allowed an unrelated request mutation")
	}
	control, candidate, proof = sequenceCheckFixture(t)
	rep := &mockReplayer{replayFn: func(context.Context, model.RecordingSession, string, *replayer.WorkerContext, []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
		t.Fatal("irreducible semantic edge sent traffic")
		return nil, nil
	}}
	r, err := NewTriager().MinimizeControlled(context.Background(), ControlledCheck{FormalCheck: FormalCheck{Candidate: candidate, Control: control, ExchangeIndex: 2, Sequence: proof, Type: model.FindingServerError, Timeout: time.Second}, HTTPStatus: 500}, MinimizeOptions{}, rep, zerolog.Nop())
	if err != nil || r.Info.Changed || r.Info.Checks != 0 || r.Info.Verdict != "unchanged" {
		t.Fatal("sequence proof was unsafely reduced", err)
	}
}

func TestSequenceSignatureIgnoresFreshValues(t *testing.T) {
	control, candidate, proof := sequenceCheckFixture(t)
	hit := anomaly.AnomalyHit{Type: model.FindingServerError, Method: "DELETE", Endpoint: "/users/42", Exchange: model.CloneExchange(candidate.Entries[2]), HitExchangeIndex: 2, ControlSession: &control, SequenceCriterion: proof, Details: model.FindingDetails{HTTPStatus: 500}}
	first := NewTriager().Signature(hit)
	hit.Exchange.Request.Path = "/users/1001"
	if NewTriager().Signature(hit) != first {
		t.Fatal("fresh producer IDs defeated sequence deduplication")
	}
	other := *proof
	other.Order = append([]int(nil), proof.Order...)
	other.Operator = "other-sequence"
	hit.SequenceCriterion = &other
	if NewTriager().Signature(hit) == first {
		t.Fatal("different sequence plans collapsed")
	}
}
