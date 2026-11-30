package db

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Observe production dispatch and optionally hold the first accepted insert.
type observedFindingBatchStore struct {
	*FindingStore
	calls   atomic.Int64
	entered chan struct{}
	release <-chan struct{}
}

func (s *observedFindingBatchStore) CreateBatchWithArtifacts(ctx context.Context, findings []model.Finding, artifacts []model.Artifact) []error {
	if s.calls.Add(1) == 1 && s.entered != nil {
		close(s.entered)
		select {
		case <-s.release:
		case <-ctx.Done():
			results := make([]error, len(findings))
			for i := range results {
				results[i] = ctx.Err()
			}
			return results
		}
	}
	return s.FindingStore.CreateBatchWithArtifacts(ctx, findings, artifacts)
}

// Rich fixtures protect the shared mapping against losing reproduction data.
func batchFindingFixture(tb testing.TB, d *Database, n int) ([]model.Finding, []model.Artifact) {
	tb.Helper()
	campaign := uuid.NewString()
	if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'finding batch')`, campaign); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, campaign)
		_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, campaign)
	})
	findings, artifacts := make([]model.Finding, n), make([]model.Artifact, n)
	for i := range findings {
		f := model.Finding{ID: uuid.NewString(), CampaignID: campaign, Signature: fmt.Sprint(i), Type: model.FindingTimeout,
			Status: model.FindingUnconfirmed, CreatedAt: time.Now().UTC().Truncate(time.Microsecond), Method: "POST", Endpoint: "/batch",
			MutationType: "json", MutationPayload: `{"payload":"'"}`, MutationOps: []string{"json:replace", "header:add"}, RegexPatterns: []string{"a+", "b?"},
			Severity: model.SeverityHigh, OWASPCategory: model.OWASPCatA05Injection, Reproducibility: 0.75, Minimized: true,
			Details:     model.FindingDetails{TimeoutMs: 150, NewJSONKeys: []string{"nested.key"}, JSONTypeChanges: []string{"string→object"}},
			LLMAnalysis: &model.LLMAnalysis{Classification: "fixture", Confidence: 0.5, ModelUsed: "no-provider-called"}}
		if i%2 == 0 {
			f.Status = model.FindingConfirmed
		}
		findings[i] = f
		artifacts[i] = model.Artifact{ID: uuid.NewString(), FindingID: f.ID, FilePath: campaign + "/" + f.ID + ".json", CreatedAt: f.CreatedAt}
	}
	return findings, artifacts
}

func TestLiveFindingBatchRoundTripAndDuplicates(t *testing.T) {
	d := performanceDatabase(t)
	store := d.NewFindingStore(zerolog.Nop())
	ctx := context.Background()
	recording := preparedRecordingFixture(t, d, 1)
	findings, artifacts := batchFindingFixture(t, d, 16)
	findings[0].SeedRecordingID = recording
	// Compare the batch path with the existing path using identical rich fields.
	control, controlReceipt := batchFindingFixture(t, d, 1)
	controlID, controlCampaign := control[0].ID, control[0].CampaignID
	control[0] = findings[0]
	control[0].ID, control[0].CampaignID = controlID, controlCampaign
	if err := store.CreateWithArtifact(ctx, control[0], controlReceipt[0]); err != nil {
		t.Fatal(err)
	}
	for i, err := range store.CreateBatchWithArtifacts(ctx, findings, artifacts) {
		if err != nil {
			t.Fatal(i, err)
		}
	}
	for i, f := range findings {
		got, err := store.GetByID(ctx, f.ID)
		if err != nil || got == nil || !reflect.DeepEqual(got.Details, f.Details) || !reflect.DeepEqual(got.LLMAnalysis, f.LLMAnalysis) ||
			!reflect.DeepEqual(got.MutationOps, f.MutationOps) || !reflect.DeepEqual(got.RegexPatterns, f.RegexPatterns) || got.MutationPayload != f.MutationPayload ||
			got.Status != f.Status || got.Reproducibility != f.Reproducibility || got.Severity != f.Severity || got.OWASPCategory != f.OWASPCategory || !got.Minimized ||
			(got.ConfirmedAt != nil) != (f.Status == model.FindingConfirmed) || got.ArtifactID != artifacts[i].ID {
			t.Fatal("finding fields changed", i, got, err)
		}
		a, err := NewArtifactStore(d.DB, zerolog.Nop()).GetByFindingID(ctx, f.ID)
		if err != nil || a == nil || a.State != "PENDING" || a.SizeBytes != 0 || a.FilePath != artifacts[i].FilePath {
			t.Fatal("atomic receipt lost", i, a, err)
		}
	}
	a, err := store.GetByID(ctx, findings[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.GetByID(ctx, control[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	a.ID, a.CampaignID, a.ArtifactID, a.ConfirmedAt = b.ID, b.CampaignID, b.ArtifactID, b.ConfirmedAt
	if !reflect.DeepEqual(a, b) {
		t.Fatal("single and batch persistence differ", a, b)
	}
	for _, err := range store.CreateBatchWithArtifacts(ctx, findings, artifacts) {
		if !errors.Is(err, model.ErrDuplicateFinding) {
			t.Fatal("retry inserted a duplicate", err)
		}
	}

	// A duplicate from this batch does not block its independent neighbour.
	more, receipts := batchFindingFixture(t, d, 3)
	more[1].Signature = more[0].Signature
	results := store.CreateBatchWithArtifacts(ctx, more, receipts)
	if results[0] != nil || !errors.Is(results[1], model.ErrDuplicateFinding) || results[2] != nil {
		t.Fatal(results)
	}
	if got, err := store.GetByID(ctx, more[1].ID); err != nil || got != nil {
		t.Fatal("duplicate left evidence", got, err)
	}
	// Invalid JSON is rejected per finding before valid neighbours enter SQL.
	invalid, invalidReceipts := batchFindingFixture(t, d, 2)
	invalid[0].LLMAnalysis.Confidence = math.NaN()
	results = store.CreateBatchWithArtifacts(ctx, invalid, invalidReceipts)
	if results[0] == nil || results[1] != nil {
		t.Fatal("serialization failure poisoned an independent finding", results)
	}
}

func TestLiveFindingBatchRollbackAndCancellation(t *testing.T) {
	d := performanceDatabase(t)
	store := d.NewFindingStore(zerolog.Nop())
	ctx := context.Background()
	for _, failure := range []string{"finding", "artifact", "quota"} {
		t.Run(failure, func(t *testing.T) {
			findings, artifacts := batchFindingFixture(t, d, 4)
			switch failure {
			case "finding":
				findings[3].SeedRecordingID = uuid.NewString()
			case "artifact":
				artifacts[3].ID = artifacts[0].ID
			case "quota":
				// Four findings fit, but their four receipts do not: rollback both.
				if _, err := d.DB.Exec(`UPDATE storage_budget SET max_rows=used_rows+4`); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _, _ = d.DB.Exec(`UPDATE storage_budget SET max_rows=1000000`) })
			}
			for _, err := range store.CreateBatchWithArtifacts(ctx, findings, artifacts) {
				if err == nil {
					t.Fatal("failed batch acknowledged a commit")
				}
			}
			var count int
			if err := d.DB.Get(&count, `SELECT COUNT(*) FROM findings WHERE campaign_id=$1`, findings[0].CampaignID); err != nil || count != 0 {
				t.Fatal("partial finding batch survived", count, err)
			}
		})
	}
	// Cancel while the first finding INSERT waits on the global quota lock.
	findings, artifacts := batchFindingFixture(t, d, 2)
	locked, err := d.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locked.Rollback() }()
	if _, err := locked.Exec(`SELECT id FROM storage_budget FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 75*time.Millisecond)
	defer cancel()
	for _, err := range store.CreateBatchWithArtifacts(short, findings, artifacts) {
		if err == nil {
			t.Fatal("cancelled batch committed")
		}
	}
	if err := locked.Rollback(); err != nil {
		t.Fatal(err)
	}
	for _, err := range store.CreateBatchWithArtifacts(ctx, findings, artifacts) {
		if err != nil {
			t.Fatal("cancelled batch leaked rows or signature locks", err)
		}
	}
}

func TestLiveFindingBatchConcurrentSignatureLocks(t *testing.T) {
	d := performanceDatabase(t)
	store := d.NewFindingStore(zerolog.Nop())
	findings, artifacts := batchFindingFixture(t, d, 16)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	var mu sync.Mutex
	created, duplicates := 0, 0
	for run := range 12 {
		wg.Go(func() {
			fs, as := append([]model.Finding(nil), findings...), append([]model.Artifact(nil), artifacts...)
			for i := range fs {
				fs[i].ID, as[i].ID = uuid.NewString(), uuid.NewString()
			}
			if run%2 == 0 {
				for i, j := 0, len(fs)-1; i < j; i, j = i+1, j-1 {
					fs[i], fs[j], as[i], as[j] = fs[j], fs[i], as[j], as[i]
				}
			}
			var results []error
			if run%3 == 0 {
				for i, f := range fs {
					results = append(results, store.CreateWithArtifact(ctx, f, as[i]))
				}
			} else {
				results = store.CreateBatchWithArtifacts(ctx, fs, as)
			}
			mu.Lock()
			defer mu.Unlock()
			for _, err := range results {
				switch {
				case err == nil:
					created++
				case errors.Is(err, model.ErrDuplicateFinding):
					duplicates++
				default:
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if created != 16 || duplicates != 12*16-16 {
		t.Fatal("signature collisions or lost acknowledgements", created, duplicates)
	}
}

// Measure durable stores with all indexes, quota triggers and commit costs.
func BenchmarkFindingBatchWrites(b *testing.B) {
	for _, n := range []int{1, 4, 16} {
		for _, batched := range []bool{false, true} {
			b.Run(fmt.Sprintf("rows_%d/batched_%t", n, batched), func(b *testing.B) {
				d := performanceDatabase(b)
				store := d.NewFindingStore(zerolog.Nop())
				findings, artifacts := batchFindingFixture(b, d, n)
				b.ReportAllocs()
				b.ResetTimer()
				for run := 0; run < b.N; run++ {
					for i := range findings {
						findings[i].ID, artifacts[i].ID = uuid.NewString(), uuid.NewString()
						findings[i].Signature = fmt.Sprintf("%d:%d", run, i)
						artifacts[i].FilePath = findings[i].CampaignID + "/" + findings[i].ID + ".json"
					}
					if batched {
						for _, err := range store.CreateBatchWithArtifacts(context.Background(), findings, artifacts) {
							if err != nil {
								b.Fatal(err)
							}
						}
					} else {
						for i, f := range findings {
							if err := store.CreateWithArtifact(context.Background(), f, artifacts[i]); err != nil {
								b.Fatal(err)
							}
						}
					}
				}
			})
		}
	}
}

func TestFindingBatchBounds(t *testing.T) {
	database, mock := newTestDB(t)
	store := NewFindingStore(database, zerolog.Nop())
	for _, tc := range []struct {
		findings  []model.Finding
		artifacts []model.Artifact
	}{
		{make([]model.Finding, 17), make([]model.Artifact, 17)},
		{make([]model.Finding, 1), nil},
		{[]model.Finding{{MutationPayload: strings.Repeat("x", maxFindingBatchBytes+1)}}, make([]model.Artifact, 1)},
	} {
		for _, err := range store.CreateBatchWithArtifacts(context.Background(), tc.findings, tc.artifacts) {
			if err == nil {
				t.Fatal("unbounded batch accepted")
			}
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal("rejected batch touched SQL", err)
	}
}
