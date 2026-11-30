package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"testing"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

// Disabled confirmation still deduplicates candidates separately from confirmed findings.
func TestControlledCandidateSignaturesWithoutConfirmation(t *testing.T) {
	for _, tc := range []struct {
		typ    model.FindingType
		suffix string
	}{
		{model.FindingTimeout, "|timeout:v2|"},
		{model.FindingServerError, "|server-error:v1|"},
		{model.FindingRegexMatch, "|formal:v1|"},
	} {
		t.Run(string(tc.typ), func(t *testing.T) {
			var findings []model.Finding
			var checked []string
			seen := map[string]bool{}
			store := &mockFindingStore{
				existsBySignatureFn: func(_ context.Context, _ string, sig string) (bool, error) {
					checked = append(checked, sig)
					return seen[sig], nil
				},
				createFn: func(_ context.Context, f model.Finding) error {
					findings = append(findings, f)
					seen[f.Signature] = true
					return nil
				},
				updateStatusFn: func(context.Context, string, model.FindingStatus) error {
					t.Fatal("a candidate must not be marked confirmed")
					return nil
				},
			}
			worker := NewWorker(WorkerConfig{
				CampaignID: "candidate-test", BaseURL: "http://target.invalid",
				Findings: store, Campaigns: &mockCampaignStore{}, Artifacts: &mockArtifactStore{},
				Triager: triage.NewTriager(), Logger: zerolog.Nop(),
				ArtifactWriter: func(context.Context, string, []byte) error { return nil },
			})
			exchange := model.Exchange{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/target"}}
			session := model.RecordingSession{ID: "seed", Entries: []model.Exchange{exchange}}
			hit := anomaly.AnomalyHit{Type: tc.typ, Method: "GET", Endpoint: "/target", Exchange: exchange}
			base := worker.processorForTest().verifier.triager.Signature(hit)
			for range 2 {
				if err := worker.processorForTest().handleHit(context.Background(), hit, session, nil, "/target", 7, nil); err != nil {
					t.Fatal(err)
				}
			}
			if len(findings) != 1 {
				t.Fatalf("created %d findings, want one deduplicated candidate", len(findings))
			}
			if findings[0].Signature != base+tc.suffix+"candidate" || findings[0].Status != model.FindingUnconfirmed {
				t.Fatalf("unexpected candidate: %+v", findings[0])
			}
			want := []string{base + tc.suffix + "confirmed", base + tc.suffix + "candidate", base + tc.suffix + "confirmed", base + tc.suffix + "candidate"}
			if len(checked) != len(want) {
				t.Fatalf("signature checks = %v, want %v", checked, want)
			}
			for i := range want {
				if checked[i] != want[i] {
					t.Fatalf("signature checks = %v, want %v", checked, want)
				}
			}
		})
	}
}

// Large responses retain the exact evidence window, including matches near the end.
func TestResponseEvidenceWindows(t *testing.T) {
	body := make([]byte, 2*maxArtifactBodySize+17)
	for i := range body {
		body[i] = byte(i*31 + i/251)
	}
	result := replayer.ExchangeResult{StatusCode: 502, RespHeaders: http.Header{"X-Evidence": {"present"}}, RespBody: body}
	for _, tc := range []struct {
		name   string
		offset int
		start  int
	}{
		{"head", -1, 0},
		{"near_start", 9, 0},
		{"middle", maxArtifactBodySize, maxArtifactBodySize / 2},
		{"near_end", len(body) - 1, len(body) - maxArtifactBodySize},
		{"past_end", len(body) + 100, len(body) - maxArtifactBodySize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := buildResponseDataAround(result, tc.offset)
			decoded, err := base64.StdEncoding.DecodeString(response.BodyB64)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(decoded, body[tc.start:tc.start+maxArtifactBodySize]) {
				t.Fatal("artifact lost the expected response window")
			}
			if !response.BodyTruncated || response.Status != 502 || response.Headers["X-Evidence"][0] != "present" {
				t.Fatalf("response metadata changed: %+v", response)
			}
		})
	}
}
