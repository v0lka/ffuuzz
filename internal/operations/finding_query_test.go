package operations

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

type findingQueryStore struct {
	FindingStore
	list func(context.Context, string, string, string, *time.Time, int, int) ([]model.Finding, error)
}

// Every accepted UUID alias must select the same campaign in both projections.
func TestFindingReadersCanonicalizeCampaignID(t *testing.T) {
	const id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	calls := 0
	s := NewEphemeral(Config{Findings: findingQueryStore{list: func(_ context.Context, campaign, _, _ string, _ *time.Time, _, _ int) ([]model.Finding, error) {
		calls++
		if campaign != id {
			t.Fatalf("storage received noncanonical campaign ID %q", campaign)
		}
		return nil, nil
	}}})
	defer func() { _ = s.Close(context.Background()) }()
	for _, alias := range []string{id, strings.ToUpper(id), "urn:uuid:" + id, "{" + id + "}", strings.ReplaceAll(id, "-", "")} {
		filter := FindingFilter{CampaignID: alias}
		if _, err := s.QueryFindings(context.Background(), filter); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ListFindings(context.Background(), filter); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 10 {
		t.Fatal("expected both readers to reach storage for every alias", calls)
	}
}

func (f findingQueryStore) ListAll(ctx context.Context, campaign, typ, status string, since *time.Time, limit, offset int) ([]model.Finding, error) {
	return f.list(ctx, campaign, typ, status, since, limit, offset)
}

func TestFindingReadersShareFiltersAndKeepTheirProjections(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	limits := []int{}
	s := NewEphemeral(Config{Findings: findingQueryStore{list: func(_ context.Context, campaign, typ, status string, since *time.Time, limit, offset int) ([]model.Finding, error) {
		limits = append(limits, limit)
		if campaign != id || typ != string(model.FindingResponseSize) || status != "CONFIRMED" || since == nil || since.Format(time.RFC3339) != "2026-01-02T03:04:05Z" || offset != 9 {
			t.Fatal("filter changed")
		}
		rows := []model.Finding{{ID: id, MutationPayload: "private-value"}, {ID: "second"}}
		return rows[:limit], nil
	}}})
	defer func() { _ = s.Close(context.Background()) }()
	f := FindingFilter{CampaignID: id, Type: string(model.FindingResponseSize), Status: "CONFIRMED", Since: "2026-01-02T03:04:05Z", Limit: 1, Offset: 9}
	local, err := s.QueryFindings(context.Background(), f)
	if err != nil || len(local) != 1 || local[0].MutationPayload != "private-value" {
		t.Fatalf("%+v %v", local, err)
	}
	preview, err := s.ListFindings(context.Background(), f)
	if err != nil || len(preview.Findings) != 1 || !preview.Redacted || preview.NextOffset == nil || *preview.NextOffset != 10 || strings.Contains(preview.Findings[0].MutationPayload, "private-value") {
		t.Fatalf("%+v %v", preview, err)
	}
	if !reflect.DeepEqual(limits, []int{1, 2}) {
		t.Fatal("local pagination or preview lookahead changed", limits)
	}
}

func TestFindingQueryRulesApplyWithoutHTTP(t *testing.T) {
	s := NewEphemeral(Config{Findings: findingQueryStore{list: func(context.Context, string, string, string, *time.Time, int, int) ([]model.Finding, error) {
		t.Fatal("invalid filter reached storage")
		return nil, nil
	}}})
	defer func() { _ = s.Close(context.Background()) }()
	for _, f := range []FindingFilter{{Limit: 51}, {Offset: -1}, {CampaignID: "bad"}, {Type: "timeout"}, {Status: "CONFIRMED "}, {Since: "yesterday"}} {
		if _, err := s.QueryFindings(context.Background(), f); err == nil {
			t.Fatalf("accepted %+v", f)
		}
		if _, err := s.ListFindings(context.Background(), f); err == nil {
			t.Fatalf("preview accepted %+v", f)
		}
	}
	for _, tt := range []struct {
		f             FindingFilter
		code, message string
	}{
		{FindingFilter{CampaignID: "bad"}, "INVALID_ID", "a valid UUID is required"},
		{FindingFilter{Type: "bad"}, "INVALID_TYPE", "unknown finding type"},
		{FindingFilter{Status: "bad"}, "INVALID_STATUS", "unknown finding status"},
		{FindingFilter{Since: "bad"}, "INVALID_SINCE", "since must be RFC3339"},
	} {
		_, _, err := NormalizeFilter(tt.f)
		e := PublicError(err)
		if e.Code != tt.code || e.Message != tt.message {
			t.Fatalf("preview contract changed: %+v", e)
		}
	}
}

func TestRecordingSelectorsShareLiteralPrefixesWithoutChangingCampaignLimits(t *testing.T) {
	for _, prefix := range []string{"", "/api", "100%", "_", `\`, `/a\_%`} {
		prepared, err := PrepareRecordingFilter("::1", prefix)
		if err != nil {
			t.Fatal(err)
		}
		campaign := CampaignRecordingFilter{Scheme: "http", Host: "::1", Port: 80, PathPrefix: prefix}
		if campaign.validate() != nil || prepared != campaign.PathPrefix {
			t.Fatal("prefix semantics differ")
		}
	}
	if _, err := PrepareRecordingFilter(strings.Repeat("h", 253), strings.Repeat("x", 2048)); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareRecordingFilter(strings.Repeat("h", 254), ""); PublicError(err).Code != "INVALID_HOST" {
		t.Fatal(err)
	}
	if _, err := PrepareRecordingFilter("::1", strings.Repeat("x", 2049)); PublicError(err).Code != "INVALID_PATH_PREFIX" {
		t.Fatal(err)
	}
	campaign := CampaignRecordingFilter{Scheme: "http", Host: "::1", Port: 80, PathPrefix: strings.Repeat("x", 2049)}
	if err := campaign.validate(); err != nil {
		t.Fatal("campaign prefix limit changed", err)
	}
}
