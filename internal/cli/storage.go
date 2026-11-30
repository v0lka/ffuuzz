package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/db"
	"ffuuzz/internal/logging"
	"ffuuzz/internal/operations"
)

// Maintenance is preview-only unless the operator explicitly requests apply.
// Evidence deletion always requires one explicit campaign/run selection.
func (c *CLI) runStorage(args []string) int {
	fs := flag.NewFlagSet("storage", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	beforeText := fs.String("before", "", "compact historical metadata older than this RFC3339 time")
	releaseStarts := fs.String("release-failed-starts-before", "", "preview releasing failed Start reservations older than this RFC3339 time; retains Stop receipts; requires stopped runtime")
	freezeTask := fs.String("freeze-autopilot-task", "", "preview irreversibly freezing one settled task history and releasing unused document reserve; requires stopped runtime")
	apply := fs.Bool("apply", false, "apply the selected maintenance operation")
	partition := fs.Bool("partition-findings", false, "preview optional offline hash partitioning by campaign")
	unpartition := fs.Bool("unpartition-findings", false, "preview returning findings to an ordinary table")
	deleteCampaign := fs.String("delete-campaign", "", "preview deleting one campaign, its findings and evidence; requires stopped runtime")
	deleteRun := fs.String("delete-run", "", "preview deleting one terminal run; findings and evidence are retained")
	retryDeletions := fs.Bool("retry-artifact-deletions", false, "finish previously committed evidence deletion; requires apply")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	// Different maintenance operations cannot be combined accidentally.
	choices := 0
	for _, selected := range []bool{*partition, *unpartition, *beforeText != "", *releaseStarts != "", *freezeTask != "", *deleteCampaign != "", *deleteRun != "", *retryDeletions} {
		if selected {
			choices++
		}
	}
	if fs.NArg() != 0 || choices > 1 {
		_, _ = fmt.Fprintln(c.stderr, "choose exactly one maintenance operation")
		return 1
	}
	selection := db.HistorySelection{CampaignID: *deleteCampaign, RunID: *deleteRun}
	if *freezeTask != "" {
		if id, err := operations.NormalizeID(*freezeTask); err != nil || id != *freezeTask {
			_, _ = fmt.Fprintln(c.stderr, "task history requires a canonical task UUID")
			return 1
		}
	}
	historyDelete := *deleteCampaign != "" || *deleteRun != ""
	if historyDelete {
		if err := selection.Validate(); err != nil {
			_, _ = fmt.Fprintln(c.stderr, "history deletion requires one canonical campaign or run UUID")
			return 1
		}
	}
	if *retryDeletions && !*apply {
		_, _ = fmt.Fprintln(c.stderr, "retry-artifact-deletions requires apply")
		return 1
	}
	var before time.Time
	cutoffText := *beforeText
	if *releaseStarts != "" {
		cutoffText = *releaseStarts
	}
	if cutoffText != "" {
		var err error
		before, err = time.Parse(time.RFC3339, cutoffText)
		if err != nil || before.After(time.Now().Add(-24*time.Hour)) {
			_, _ = fmt.Fprintln(c.stderr, "before must be an RFC3339 time at least 24 hours old")
			return 1
		}
	}
	if *apply && choices == 0 {
		_, _ = fmt.Fprintln(c.stderr, "apply requires an explicit maintenance operation")
		return 1
	}
	cfg, err := config.Load(nil)
	if err != nil {
		_, _ = fmt.Fprintln(c.stderr, "invalid storage configuration")
		return 1
	}
	d, err := db.OpenExisting(cfg.DatabaseURI, logging.New(c.stderr), cfg.DatabasePool)
	if err != nil {
		_, _ = fmt.Fprintln(c.stderr, "storage unavailable")
		return 1
	}
	defer func() { _ = d.Close() }()
	if *freezeTask != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		result, err := d.FreezeAutopilotHistory(ctx, *freezeTask, *apply)
		if err != nil {
			c.historyStorageError(err)
			return 1
		}
		if err = json.NewEncoder(c.stdout).Encode(result); err != nil {
			return 1
		}
		return 0
	}
	if historyDelete || *retryDeletions {
		return c.runHistoryStorage(d, cfg.ArtifactDir, selection, *apply, *retryDeletions)
	}
	// Explicit retirement releases quota while retaining the existing receipt rows.
	if *releaseStarts != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		result, err := d.ReleaseFailedStartReservations(ctx, before, *apply)
		if err != nil {
			c.historyStorageError(err)
			return 1
		}
		if err := json.NewEncoder(c.stdout).Encode(map[string]any{"start_reservations": result, "offline_required": true, "stop_receipts_retained": true, "idempotency_keys_retained": true, "evidence_retained": true}); err != nil {
			return 1
		}
		return 0
	}
	// Layout changes require a stopped runtime and an explicit apply request.
	if *partition || *unpartition {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		layout, err := d.FindingsLayout(ctx)
		if err != nil {
			_, _ = fmt.Fprintln(c.stderr, "findings layout unavailable")
			return 1
		}
		if *apply {
			if err := d.SetFindingsPartitioning(ctx, *partition); err != nil {
				_, _ = fmt.Fprintln(c.stderr, "findings layout change failed; inspect the current layout and database compatibility before retrying")
				return 1
			}
		}
		if err := json.NewEncoder(c.stdout).Encode(map[string]any{"layout_before": layout, "requested_partitioned": *partition, "applied": *apply, "offline_required": true, "evidence_retained": true}); err != nil {
			return 1
		}
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	status, err := d.StorageUsage(ctx)
	if err != nil {
		_, _ = fmt.Fprintln(c.stderr, "storage usage unavailable; check database availability and schema")
		return 1
	}
	counts := map[string]int64{}
	if !before.IsZero() {
		for name, query := range map[string]string{
			"expired_baselines":    `SELECT COUNT(*) FROM baseline_snapshots WHERE expires_at<$1 AND measured_at<$1`,
			"completed_crawl_jobs": `SELECT COUNT(*) FROM crawl_jobs WHERE updated_at<$1 AND status IN ('STOPPED','FINISHED','FAILED')`,
			"operation_previews":   `SELECT COUNT(*) FROM operation_requests WHERE updated_at<$1 AND status IN ('COMPLETED','FAILED','INTERRUPTED') AND result<>'null'::jsonb`,
		} {
			var n int64
			if err := d.DB.GetContext(ctx, &n, query, before); err != nil {
				_, _ = fmt.Fprintln(c.stderr, "storage metadata counts unavailable; check database availability and schema")
				return 1
			}
			counts[name] = n
		}
	}
	if *apply {
		if err := d.CompactHistory(ctx, before); err != nil {
			_, _ = fmt.Fprintln(c.stderr, "metadata compaction incomplete; completed batches are preserved; retry the same operation")
			return 1
		}
	}
	if err := json.NewEncoder(c.stdout).Encode(map[string]any{"usage_before": status, "eligible_metadata": counts, "applied": *apply, "evidence_retained": true, "idempotency_keys_retained": true}); err != nil {
		return 1
	}
	return 0
}

// SQL commits before file removal; pending receipts remain observable on failure.
func (c *CLI) runHistoryStorage(d *db.Database, dir string, selection db.HistorySelection, apply, retry bool) int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if retry {
		n, err := d.CollectArtifactDeletions(ctx, dir)
		if err != nil {
			c.historyStorageError(err)
			return 1
		}
		if err := json.NewEncoder(c.stdout).Encode(map[string]any{"artifact_files_collected": n, "applied": true, "offline_required": true}); err != nil {
			return 1
		}
		return 0
	}
	result, err := d.DeleteHistory(ctx, selection, dir, apply)
	if err != nil {
		c.historyStorageError(err)
		return 1
	}
	var collectErr error
	if apply && result.PendingArtifacts > 0 {
		var collected int64
		collected, collectErr = d.CollectArtifactDeletions(ctx, dir)
		result.PendingArtifacts -= collected
	}
	if err := json.NewEncoder(c.stdout).Encode(result); err != nil {
		return 1
	}
	if collectErr != nil {
		_, _ = fmt.Fprintln(c.stderr, "history deletion committed; file cleanup is pending; retry with storage -retry-artifact-deletions -apply using the original artifact directory")
		return 1
	}
	return 0
}

// Storage paths and PostgreSQL diagnostics stay out of command output.
func (c *CLI) historyStorageError(err error) {
	// A lost commit acknowledgement does not prove rollback; avoid promising it.
	message := "history maintenance failed; inspect the selected history and pending cleanup before retrying"
	switch {
	case errors.Is(err, db.ErrTaskHistorySchema):
		message = "apply storage migration 049 with the updated application before freezing task history"
	case errors.Is(err, db.ErrTaskHistoryUnsettled):
		message = "task must have settled work and a published sealed report before freezing history"
	case errors.Is(err, db.ErrRuntimeOwned):
		message = "stop the FFUUZZ runtime before history maintenance"
	case errors.Is(err, db.ErrHistoryNotFound):
		message = "selected campaign or run was not found"
	case errors.Is(err, db.ErrHistoryActiveRun):
		message = "stop or recover the active run before deleting its history"
	case errors.Is(err, db.ErrCleanupPending):
		message = "finish pending cleanup with storage -retry-artifact-deletions -apply before another deletion"
	case errors.Is(err, db.ErrCleanupRoot):
		message = "pending cleanup requires the original configured artifact directory"
	}
	_, _ = fmt.Fprintln(c.stderr, message)
}
