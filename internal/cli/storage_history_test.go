package cli

import (
	"bytes"
	"strings"
	"testing"
)

// Reject dangerous or ambiguous selections before loading any DB configuration.
func TestStorageHistoryArguments(t *testing.T) {
	id := "11111111-1111-4111-8111-111111111111"
	for _, args := range [][]string{
		{"-delete-campaign", "bad", "-apply"},
		{"-delete-campaign", id, "-delete-run", id},
		{"-delete-campaign", id, "-before", "2020-01-01T00:00:00Z"},
		{"-delete-run", id, "-partition-findings"},
		{"-retry-artifact-deletions"},
		{"-retry-artifact-deletions", "-apply", "-delete-campaign", id},
		{"-release-failed-starts-before", "invalid"},
		{"-release-failed-starts-before", "2999-01-01T00:00:00Z", "-apply"},
		{"-release-failed-starts-before", "2020-01-01T00:00:00Z", "-before", "2020-01-01T00:00:00Z"},
		{"-release-failed-starts-before", "2020-01-01T00:00:00Z", "-delete-run", id},
		{"-freeze-autopilot-task", "invalid", "-apply"},
		{"-freeze-autopilot-task", id, "-delete-run", id},
		{"-freeze-autopilot-task", id, "-before", "2020-01-01T00:00:00Z"},
	} {
		var out, diagnostic bytes.Buffer
		if code := New(&out, &diagnostic).runStorage(args); code != 1 || out.Len() != 0 || strings.Contains(diagnostic.String(), "storage unavailable") {
			t.Fatal("invalid selection reached storage", args, code, diagnostic.String())
		}
	}
}
