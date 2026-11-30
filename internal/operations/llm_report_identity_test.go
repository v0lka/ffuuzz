package operations

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

// A strict store also verifies normalization before reads and cancellation writes.
type reportIdentityStore struct {
	LLMReportStore
	writeErr error
}

func (s *reportIdentityStore) GetLLMReport(_ context.Context, id string) (*model.LLMReport, error) {
	if id != canonicalCampaignID {
		return nil, errors.New("noncanonical report identity")
	}
	return &model.LLMReport{ID: id, Status: "running"}, nil
}

func (s *reportIdentityStore) CancelLLMReport(ctx context.Context, id string) (*model.LLMReport, error) {
	if s.writeErr != nil {
		return nil, s.writeErr
	}
	r, err := s.GetLLMReport(ctx, id)
	if err == nil {
		r.Status = "cancelled"
	}
	return r, err
}

// Accepted cancellation reaches the live handle synchronously, without SQL polling.
func TestReportCancellationNormalizesUUIDAliases(t *testing.T) {
	for _, id := range []string{canonicalCampaignID, strings.ToUpper(canonicalCampaignID), "urn:uuid:" + canonicalCampaignID, "{" + canonicalCampaignID + "}", strings.ReplaceAll(canonicalCampaignID, "-", "")} {
		t.Run(id, func(t *testing.T) {
			s := NewEphemeral(Config{LLMReports: &reportIdentityStore{}})
			defer func() { _ = s.Close(context.Background()) }()
			started := make(chan context.Context, 1)
			if err := s.Tasks.Start("llm_report", canonicalCampaignID, 1, time.Now().Add(time.Minute), func(ctx context.Context) {
				started <- ctx
				<-ctx.Done()
			}); err != nil {
				t.Fatal(err)
			}
			active := <-started
			row, err := s.CancelLLMReport(context.Background(), id)
			if err != nil || row.Status != "cancelled" || active.Err() == nil {
				t.Fatal(row, err, active.Err())
			}
		})
	}
}

func TestReportCancellationRejectsInvalidIDsAndFailedWrites(t *testing.T) {
	sentinel := errors.New("cancel write failed")
	s := NewEphemeral(Config{LLMReports: &reportIdentityStore{writeErr: sentinel}})
	defer func() { _ = s.Close(context.Background()) }()
	if _, err := s.CancelLLMReport(context.Background(), "invalid"); PublicError(err).Code != "INVALID_ID" {
		t.Fatal(err)
	}
	started := make(chan context.Context, 1)
	if err := s.Tasks.Start("llm_report", canonicalCampaignID, 1, time.Now().Add(time.Minute), func(ctx context.Context) {
		started <- ctx
		<-ctx.Done()
	}); err != nil {
		t.Fatal(err)
	}
	active := <-started
	if _, err := s.CancelLLMReport(context.Background(), canonicalCampaignID); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if active.Err() != nil {
		t.Fatal("failed cancellation write stopped the live task")
	}
}
