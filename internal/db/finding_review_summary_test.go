package db

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/operations/contract"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

func TestFindingReviewSummaryKeepsAbsenceAndExplicitZero(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		wantNil    bool
		priority   *int
	}{
		{name: "no review", wantNil: true},
		{name: "null projection", data: "null", wantNil: true},
		{name: "unknown is reviewed", data: `{"revision":3,"label":"unknown"}`},
		{name: "priority cleared", data: `{"revision":2,"label":"true_positive"}`},
		{name: "zero is assigned", data: `{"revision":2,"label":"false_positive","priority":0}`, priority: new(int)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			summary, err := (findingRow{HumanReview: []byte(tc.data)}).reviewSummary()
			if err != nil || (summary == nil) != tc.wantNil {
				t.Fatalf("summary=%+v err=%v", summary, err)
			}
			if summary != nil && !reflect.DeepEqual(summary.Priority, tc.priority) {
				t.Fatalf("priority=%v want=%v", summary.Priority, tc.priority)
			}
		})
	}
	for _, data := range []string{`{`, `{"revision":0,"label":"unknown"}`, `{"revision":1,"label":"CONFIRMED"}`, `{"revision":1,"label":"unknown","priority":0}`, `{"revision":1,"label":"true_positive","priority":4}`} {
		if _, err := (findingRow{HumanReview: []byte(data)}).reviewSummary(); err == nil {
			t.Fatalf("invalid review was treated as absent or usable: %s", data)
		}
	}
}

func TestFindingFilteredReadBindsGlobalPredicatesBeforePagination(t *testing.T) {
	database, mock := newTestDB(t)
	store := NewFindingStore(database, zerolog.Nop())
	// One latest-revision SQL projection supplies both filters and displayed data.
	mock.ExpectQuery(`FROM findings f LEFT JOIN LATERAL .+ FROM finding_reviews WHERE finding_id=f.id ORDER BY revision DESC LIMIT 1 .+ WHERE f.campaign_id = \$1 AND f.severity = \$2 AND latest_review.label = \$3 AND latest_review.priority = to_jsonb\(\$4::integer\) ORDER BY f.created_at DESC, f.id DESC LIMIT \$5 OFFSET \$6`).
		WithArgs("campaign", "HIGH", "false_positive", "0", 1, 21).
		WillReturnRows(sqlmock.NewRows([]string{"id", "human_review"}).AddRow("finding", `{"revision":2,"label":"false_positive","priority":0}`))
	mock.ExpectQuery(`SELECT DISTINCT ON .+ FROM artifacts`).WillReturnRows(sqlmock.NewRows([]string{"finding_id", "id"}))
	rows, err := store.ListFiltered(context.Background(), contract.FindingReadFilter{CampaignID: "campaign", Severity: "HIGH", ReviewLabel: "false_positive", ReviewPriority: "0"}, 1, 21)
	if err != nil || len(rows) != 1 || rows[0].HumanReview == nil || rows[0].HumanReview.Priority == nil || *rows[0].HumanReview.Priority != 0 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	encoded, _ := json.Marshal(rows[0].HumanReview)
	if string(encoded) != `{"revision":2,"label":"false_positive","priority":0}` {
		t.Fatal("summary wire shape changed", string(encoded))
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestFindingQueryKeepsUnreviewedSeparateFromUnknownAndMissingPriority(t *testing.T) {
	q := newFindingsQuery()
	q.withReviewFilter(contract.FindingReadFilter{ReviewLabel: "unreviewed", ReviewPriority: "unassigned"})
	query, args := q.build(20, 0)
	if !strings.Contains(query, "latest_review.revision IS NULL") || !strings.Contains(query, "latest_review.priority IS NULL OR latest_review.priority = 'null'::jsonb") || !reflect.DeepEqual(args, []any{20, 0}) {
		t.Fatalf("query=%s args=%v", query, args)
	}
}
