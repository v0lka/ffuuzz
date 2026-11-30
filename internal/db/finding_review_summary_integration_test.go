package db

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/contract"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func TestFindingReviewSummaryLatestRevisionAndServerFilteredPages(t *testing.T) {
	fixture := browserCaptureDatabase(t)
	ctx := context.Background()
	campaign := uuid.NewString()
	if _, err := fixture.admin.ExecContext(ctx, `INSERT INTO campaigns(id,name) VALUES($1,'review summary fixture')`, campaign); err != nil {
		t.Fatal(err)
	}
	store := NewFindingStore(fixture.db.DB, zerolog.Nop())
	learning := NewLearningStore(fixture.db.DB)
	ids := make([]string, 30)
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for i := range ids {
		ids[i] = uuid.NewString()
		severity := "MEDIUM"
		if i == 27 || i == 28 {
			severity = "HIGH"
		}
		_, err := fixture.admin.ExecContext(ctx, `INSERT INTO findings(id,campaign_id,type,status,signature,created_at,method,endpoint,details,severity)
		 VALUES($1,$2,'SERVER_ERROR','UNCONFIRMED',$5,$3,'GET','/review-fixture','{}'::jsonb,$4)`, ids[i], campaign, at.Add(-time.Duration(i)*time.Minute), severity, ids[i])
		if err != nil {
			t.Fatal(err)
		}
	}
	priority := func(n int) *int { return &n }
	add := func(index, revision int, label string, p *int) {
		t.Helper()
		// Created-at order deliberately differs from revision order.
		review := model.FindingReview{ID: uuid.NewString(), FindingID: ids[index], Revision: revision, Label: label, Priority: p, Reviewer: "PRIVATE_AUTHOR", Reason: "PRIVATE_NOTE", CreatedAt: at.Add(-time.Duration(revision) * time.Hour)}
		if err := learning.AddReview(ctx, campaign, review, revision-1); err != nil {
			t.Fatal(err)
		}
	}
	add(24, 1, "true_positive", priority(3))
	add(24, 2, "false_positive", priority(0))
	add(25, 1, "true_positive", priority(2))
	add(25, 2, "true_positive", nil)
	add(26, 1, "true_positive", priority(3))
	add(26, 2, "unknown", nil)
	add(28, 1, "true_positive", priority(3))
	add(29, 1, "false_positive", nil)
	for _, tc := range []struct {
		name          string
		filter        contract.FindingReadFilter
		limit, offset int
		want          []string
	}{
		{"filter reaches beyond first twenty", contract.FindingReadFilter{ReviewLabel: "false_positive", ReviewPriority: "0"}, 1, 0, []string{ids[24]}},
		{"latest revision clears priority", contract.FindingReadFilter{ReviewLabel: "true_positive", ReviewPriority: "unassigned"}, 20, 0, []string{ids[25]}},
		{"explicit unknown", contract.FindingReadFilter{ReviewLabel: "unknown"}, 20, 0, []string{ids[26]}},
		{"offset follows review filtering", contract.FindingReadFilter{ReviewLabel: "true_positive"}, 1, 1, []string{ids[28]}},
		{"formal severity and human values combine", contract.FindingReadFilter{Severity: "HIGH", ReviewLabel: "true_positive", ReviewPriority: "3"}, 20, 0, []string{ids[28]}},
		{"unknown cannot retain old priority", contract.FindingReadFilter{ReviewLabel: "unknown", ReviewPriority: "3"}, 20, 0, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.filter.CampaignID = campaign
			rows, err := store.ListFiltered(ctx, tc.filter, tc.limit, tc.offset)
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, len(rows))
			for i := range rows {
				got[i] = rows[i].ID
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got=%v want=%v", got, tc.want)
			}
		})
	}
	rows, err := store.ListFiltered(ctx, contract.FindingReadFilter{CampaignID: campaign, ReviewLabel: "unreviewed"}, 50, 0)
	if err != nil || len(rows) != 25 {
		t.Fatalf("unreviewed count=%d err=%v", len(rows), err)
	}
	for _, row := range rows {
		if row.HumanReview != nil {
			t.Fatal("unknown was conflated with no review", row)
		}
	}
	global, err := store.ListFiltered(ctx, contract.FindingReadFilter{ReviewLabel: "false_positive", ReviewPriority: "0"}, 1, 0)
	if err != nil || len(global) != 1 || global[0].ID != ids[24] {
		t.Fatalf("global selection was paginated before filtering: %+v %v", global, err)
	}
	for index, revision := range map[int]int{24: 2, 25: 2, 26: 2, 28: 1} {
		finding, err := store.GetByID(ctx, ids[index])
		if err != nil || finding == nil || finding.HumanReview == nil || finding.HumanReview.Revision != revision {
			t.Fatalf("detail index=%d finding=%+v err=%v", index, finding, err)
		}
		data, _ := json.Marshal(finding.HumanReview)
		if strings.Contains(string(data), "PRIVATE") || strings.Contains(string(data), "reviewer") || strings.Contains(string(data), "reason") {
			t.Fatal("private review data leaked", string(data))
		}
		if index == 24 && (finding.HumanReview.Priority == nil || *finding.HumanReview.Priority != 0) {
			t.Fatal("zero priority lost")
		}
		if index == 25 && finding.HumanReview.Priority != nil {
			t.Fatal("cleared priority resurrected")
		}
		if finding.Status != model.FindingUnconfirmed {
			t.Fatal("review changed formal finding status")
		}
	}
}
