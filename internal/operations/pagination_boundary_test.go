package operations

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// Lookahead must not advertise a cursor that the next request cannot use.
func TestFindingAndTreeContinuationsRespectOffsetCap(t *testing.T) {
	for _, offset := range []int{MaxPageOffset - 1, MaxPageOffset} {
		t.Run(map[bool]string{false: "before_cap", true: "at_cap"}[offset == MaxPageOffset], func(t *testing.T) {
			service := NewEphemeral(Config{
				Findings: findingQueryStore{list: func(_ context.Context, _, _, _ string, _ *time.Time, limit, gotOffset int) ([]model.Finding, error) {
					if limit != 2 || gotOffset != offset {
						t.Fatal("bounded lookahead changed", limit, gotOffset)
					}
					return []model.Finding{{ID: uuid.NewString()}, {ID: uuid.NewString()}}, nil
				}},
				Recordings: treeRowsStore{rows: []model.TreeEntry{{Scheme: "https", Host: "example.invalid", Port: 443, Path: "/a", Count: 1}, {Scheme: "https", Host: "example.invalid", Port: 443, Path: "/b", Count: 1}}},
			})
			defer func() { _ = service.Close(context.Background()) }()
			findings, err := service.ListFindings(context.Background(), FindingFilter{Limit: 1, Offset: offset})
			if err != nil || len(findings.Findings) != 1 || !findings.Partial {
				t.Fatal("missing finding partial state", findings, err)
			}
			tree, err := service.Tree(context.Background(), 1, offset)
			if err != nil || len(tree.Entries) != 1 || !tree.Partial {
				t.Fatal("missing tree partial state", tree, err)
			}
			local, err := service.RecordingTreePage(context.Background(), 1, offset)
			if err != nil || !local.Partial {
				t.Fatal("REST projection lost tree partial state", local, err)
			}
			for _, cursor := range []*int{findings.NextOffset, tree.NextOffset, local.NextOffset} {
				if offset == MaxPageOffset {
					if cursor != nil {
						t.Fatal("invalid continuation emitted", *cursor)
					}
				} else if cursor == nil || *cursor != MaxPageOffset || ValidatePage(1, *cursor) != nil {
					t.Fatal("valid boundary continuation lost", cursor)
				}
			}
			for _, format := range []string{"json", "csv", "html", "markdown"} {
				out, err := service.Export(context.Background(), ExportInput{Format: format, Filter: FindingFilter{Limit: 1, Offset: offset}})
				if err != nil || out == nil || !out.Partial {
					t.Fatal("export lost incomplete page", format, err)
				}
				if offset == MaxPageOffset && out.NextOffset != nil {
					t.Fatal("export emitted invalid continuation", format, *out.NextOffset)
				}
				if offset < MaxPageOffset && (out.NextOffset == nil || ValidatePage(1, *out.NextOffset) != nil) {
					t.Fatal("export lost valid cursor", format)
				}
				if format == "json" {
					var report findingreport.Report
					if json.Unmarshal([]byte(out.Content), &report) != nil || !report.Partial {
						t.Fatal("JSON document lost partial state")
					}
				}
			}
		})
	}
}

// Byte-budget trimming uses the same cursor validation as count-based trimming.
func TestFindingByteBudgetContinuationsRespectOffsetCap(t *testing.T) {
	for _, offset := range []int{MaxPageOffset - 1, MaxPageOffset} {
		service := NewEphemeral(Config{Findings: findingQueryStore{list: func(context.Context, string, string, string, *time.Time, int, int) ([]model.Finding, error) {
			return []model.Finding{{ID: uuid.NewString(), MutationOps: []string{strings.Repeat("x", 70<<10)}}, {ID: uuid.NewString(), MutationOps: []string{strings.Repeat("y", 70<<10)}}}, nil
		}}})
		page, err := service.ListFindings(context.Background(), FindingFilter{Limit: 3, Offset: offset})
		if err != nil || !page.Partial || len(page.Findings) != 1 {
			t.Fatal("byte budget did not create a partial page", err)
		}
		if offset == MaxPageOffset {
			if page.NextOffset != nil {
				t.Fatal("byte cap emitted invalid cursor")
			}
		} else if page.NextOffset == nil || *page.NextOffset != MaxPageOffset || ValidatePage(3, *page.NextOffset) != nil {
			t.Fatal("byte cap lost usable cursor")
		}
		_ = service.Close(context.Background())
	}
}

// A rendered export can reach its byte cap after the finding page already fit.
func TestExportRenderByteBudgetPreservesPartialState(t *testing.T) {
	rows := make([]model.Finding, 50)
	for i := range rows {
		rows[i] = model.Finding{ID: uuid.NewString(), Method: strings.Repeat("M", 2000), Endpoint: "/target"}
	}
	for _, offset := range []int{0, MaxPageOffset} {
		service := NewEphemeral(Config{Findings: findingQueryStore{list: func(context.Context, string, string, string, *time.Time, int, int) ([]model.Finding, error) {
			return rows, nil
		}}})
		page, err := service.ListFindings(context.Background(), FindingFilter{Limit: 50, Offset: offset})
		if err != nil || page.Partial || len(page.Findings) != len(rows) {
			t.Fatal("fixture exceeds the finding-page budget", len(page.Findings), err)
		}
		out, err := service.Export(context.Background(), ExportInput{Format: "json", Filter: FindingFilter{Offset: offset}})
		if err != nil || out == nil || !out.Partial || len(out.Content) > MaxOutputBytes/2 {
			t.Fatal("rendered preview lost bounded incompleteness", err, out != nil && out.Partial, func() int {
				if out == nil {
					return 0
				}
				return len(out.Content)
			}())
		}
		var report findingreport.Report
		if err := json.Unmarshal([]byte(out.Content), &report); err != nil || !report.Partial || len(report.Entries) == 0 || len(report.Entries) >= len(rows) {
			t.Fatal("fixture did not trim export entries", err)
		}
		if offset == 0 {
			if out.NextOffset == nil || *out.NextOffset != len(report.Entries) || ValidatePage(50, *out.NextOffset) != nil {
				t.Fatal("rendered export cursor skipped a finding")
			}
		} else if out.NextOffset != nil {
			t.Fatal("rendered export emitted invalid cursor")
		}
		_ = service.Close(context.Background())
	}
}

// A terminal finding page is complete regardless of its starting offset.
func TestTerminalFindingPageAndExportDoNotClaimPartial(t *testing.T) {
	service := NewEphemeral(Config{Findings: findingQueryStore{list: func(context.Context, string, string, string, *time.Time, int, int) ([]model.Finding, error) {
		return []model.Finding{{ID: uuid.NewString()}}, nil
	}}})
	defer func() { _ = service.Close(context.Background()) }()
	for _, offset := range []int{0, MaxPageOffset} {
		page, err := service.ListFindings(context.Background(), FindingFilter{Limit: 1, Offset: offset})
		if err != nil || page.Partial || page.NextOffset != nil {
			t.Fatal("terminal page marked partial", page, err)
		}
		out, err := service.Export(context.Background(), ExportInput{Format: "json", Filter: FindingFilter{Limit: 1, Offset: offset}})
		if err != nil || out.Partial || out.NextOffset != nil {
			t.Fatal("terminal export marked partial", err)
		}
	}
}
