package operations

import (
	"context"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/contract"
)

type reviewQueryStore struct {
	FindingStore
	read func(contract.FindingReadFilter, int, int) ([]model.Finding, error)
}

func (s reviewQueryStore) ListFiltered(_ context.Context, filter contract.FindingReadFilter, limit, offset int) ([]model.Finding, error) {
	return s.read(filter, limit, offset)
}

func TestFindingReviewFiltersShareFullQueryPreviewAndExportSelection(t *testing.T) {
	count := 0
	service := NewEphemeral(Config{Findings: reviewQueryStore{read: func(filter contract.FindingReadFilter, limit, offset int) ([]model.Finding, error) {
		count++
		if filter.Severity != "HIGH" || filter.ReviewLabel != "false_positive" || filter.ReviewPriority != "0" || offset != 21 || (limit != 1 && limit != 2) {
			t.Fatalf("selection changed: %+v limit=%d offset=%d", filter, limit, offset)
		}
		return []model.Finding{}, nil
	}}})
	defer func() { _ = service.Close(context.Background()) }()
	filter := FindingFilter{Severity: "HIGH", ReviewLabel: "false_positive", ReviewPriority: "0", Limit: 1, Offset: 21}
	if _, err := service.QueryFindings(context.Background(), filter); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ListFindings(context.Background(), filter); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Export(context.Background(), ExportInput{Filter: filter, Format: "json"}); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("expected the same storage reader for all projections, got %d", count)
	}
}

func TestFindingReviewFiltersRejectInvalidValuesAndUnavailableStorage(t *testing.T) {
	service := NewEphemeral(Config{Findings: findingQueryStore{list: func(context.Context, string, string, string, *time.Time, int, int) ([]model.Finding, error) {
		t.Fatal("expanded selection fell back to unfiltered storage")
		return nil, nil
	}}})
	defer func() { _ = service.Close(context.Background()) }()
	for _, tc := range []struct {
		filter FindingFilter
		code   string
	}{
		{FindingFilter{Severity: "high"}, "INVALID_SEVERITY"},
		{FindingFilter{ReviewLabel: "CONFIRMED"}, "INVALID_REVIEW_LABEL"},
		{FindingFilter{ReviewPriority: "4"}, "INVALID_REVIEW_PRIORITY"},
		{FindingFilter{ReviewPriority: "0.0"}, "INVALID_REVIEW_PRIORITY"},
		{FindingFilter{ReviewLabel: "unreviewed"}, "UNAVAILABLE"},
		{FindingFilter{ReviewPriority: "unassigned"}, "UNAVAILABLE"},
	} {
		_, err := service.QueryFindings(context.Background(), tc.filter)
		if err == nil || PublicError(err).Code != tc.code {
			t.Fatalf("filter=%+v expected=%s err=%v", tc.filter, tc.code, err)
		}
	}
}
