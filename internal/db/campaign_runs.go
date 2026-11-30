package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"ffuuzz/internal/model"
)

// BeginRun reserves the lifecycle and freezes configuration in one quota-protected transaction.
func (s *CampaignStore) BeginRun(ctx context.Context, c *model.Campaign, run model.CampaignRun) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	build, err := json.Marshal(model.CopyBuildInfo(run.Build))
	if err != nil {
		return err
	}
	cfg, err := json.Marshal(model.ResolveCampaignRunConfig(run.Config))
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // committed transactions are already closed
	if err := lockEditableCampaign(ctx, tx, c.ID); err != nil {
		return err
	}
	// Refuse stale editable settings as well as a stale lifecycle state.
	var current []byte
	if err := tx.GetContext(ctx, &current, "SELECT config FROM campaigns WHERE id=$1 AND status=$2", c.ID, c.Status); err != nil {
		return err
	}
	var stored model.CampaignConfig
	if err := json.Unmarshal(current, &stored); err != nil {
		return err
	}
	normalized, err := json.Marshal(model.ResolveCampaignRunConfig(stored))
	if err != nil {
		return err
	}
	if run.SourceRunID == "" && string(normalized) != string(cfg) {
		return model.ErrCampaignNotEditable
	}
	// Repeated runs use only a compatible, retained source owned by this campaign.
	if run.SourceRunID != "" {
		var valid bool
		if err := tx.GetContext(ctx, &valid, `SELECT EXISTS(SELECT 1 FROM campaign_runs r JOIN campaign_run_inputs i ON i.run_id=r.id
 WHERE r.id=$1 AND r.campaign_id=$2 AND r.status IN ('STOPPED','FINISHED','FAILED')
 AND i.expires_at>statement_timestamp() AND i.version=$3 AND r.config=$4::jsonb
 AND r.seed=$5 AND r.config_version=$6 AND r.algorithm_version=$7 AND r.recording_ids=$8::jsonb)`,
			run.SourceRunID, c.ID, model.CampaignRunInputVersion, cfg, run.Seed, run.ConfigVersion, run.AlgorithmVersion, mustRecordingIDs(run.RecordingIDs)); err != nil {
			return err
		}
		if !valid {
			return model.ErrRunInputsUnavailable
		}
	}

	var linked []string
	if err := tx.SelectContext(ctx, &linked, campaignRecordingIDsQuery, c.ID); err != nil {
		return err
	}
	requested := append([]string(nil), run.RecordingIDs...)
	slices.Sort(requested)
	if run.SourceRunID != "" {
		linked = requested
	}
	controlled := false
	if frozen, ok := model.FrozenCampaignInputFromContext(ctx); ok {
		ids := append([]string(nil), frozen.RecordingIDs...)
		slices.Sort(ids)
		controlled = frozen.CampaignID == c.ID && run.AlgorithmVersion == model.FrozenCampaignRunAlgorithmVersion && len(linked) == 0 && slices.Equal(ids, requested) && slices.Equal(frozen.RecordingIDs, run.RecordingIDs)
		if !controlled {
			return model.ErrCampaignNotEditable
		}
	}
	if !controlled && !slices.Equal(linked, requested) {
		return model.ErrCampaignNotEditable
	}
	if controlled {
		linked = append([]string(nil), run.RecordingIDs...)
	}
	if linked == nil {
		linked = []string{}
	}
	ids, err := json.Marshal(linked)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO campaign_runs(id,campaign_id,status,created_at,seed,config_version,algorithm_version,config,recording_ids,source_run_id,build_info)
 VALUES($1,$2,'STARTING',$3,$4,$5,$6,$7,$8,$9,$10)`, run.ID, c.ID, run.CreatedAt, run.Seed, run.ConfigVersion, run.AlgorithmVersion, cfg, ids, run.SourceRunID, build)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE campaigns SET status='STARTING',active_run_id=$1,started_at=$2,finished_at=NULL,updated_at=$2,run_tests_start=tests_done,execution_stats='{}' WHERE id=$3`, run.ID, run.CreatedAt, c.ID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// Persist the corpus identity once before any target traffic is sent.
func (s *CampaignStore) PrepareRun(ctx context.Context, id, digest string) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	res, err := s.db.ExecContext(ctx, `UPDATE campaign_runs SET corpus_sha256=$1 WHERE id=$2 AND status='STARTING' AND (corpus_sha256='' OR corpus_sha256=$1)`, digest, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("run preparation not acknowledged")
	}
	return nil
}

// CompleteRun publishes final measurements and terminal state atomically and idempotently.
func (s *CampaignStore) CompleteRun(ctx context.Context, id string, status model.CampaignStatus, stats model.ExecutionStats, reason string) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if !status.Terminal() {
		return errors.New("run completion requires terminal status")
	}
	data, err := json.Marshal(stats)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // committed transactions are already closed
	if _, err = tx.ExecContext(ctx, "SELECT id FROM storage_budget WHERE id FOR UPDATE"); err != nil {
		return err
	}
	var campaignID string
	err = tx.GetContext(ctx, &campaignID, `SELECT campaign_id FROM campaign_runs WHERE id=$1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var activeID sql.NullString
	if err = tx.GetContext(ctx, &activeID, `SELECT active_run_id FROM campaigns WHERE id=$1 FOR UPDATE`, campaignID); err != nil {
		return err
	}
	var previous model.CampaignStatus
	if err = tx.GetContext(ctx, &previous, `SELECT status FROM campaign_runs WHERE id=$1 FOR UPDATE`, id); err != nil {
		return err
	}
	// Lost acknowledgement retries succeed only for the same immutable run outcome.
	if previous.Terminal() {
		var matches bool
		err = tx.GetContext(ctx, &matches, `SELECT status=$2 AND execution_stats=$3::jsonb AND completion_reason=$4 FROM campaign_runs WHERE id=$1`, id, status, data, reason)
		if err != nil {
			return err
		}
		if !matches {
			return errors.New("run already completed differently")
		}
		return tx.Commit()
	}
	if !activeID.Valid || activeID.String != id {
		return errors.New("run ownership changed")
	}
	now := time.Now().UTC()
	_, err = tx.ExecContext(ctx, `UPDATE campaign_runs SET status=$1,finished_at=$2,execution_stats=$3,completion_reason=$4 WHERE id=$5`, status, now, data, reason, id)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE campaigns SET status=$1,finished_at=$2,updated_at=$2,execution_stats=$3 WHERE id=$4 AND active_run_id=$5`, status, now, data, campaignID, id)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *CampaignStore) UpdateRunExecutionStats(ctx context.Context, id string, stats model.ExecutionStats) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	data, err := json.Marshal(stats)
	if err != nil {
		return err
	}
	// A late periodic snapshot cannot rewrite a terminal run or a newer parent projection.
	result, err := s.db.ExecContext(ctx, `WITH updated AS (
 UPDATE campaign_runs SET execution_stats=$1 WHERE id=$2 AND status IN ('STARTING','RUNNING','STOPPING') RETURNING campaign_id,id)
 UPDATE campaigns SET execution_stats=$1 WHERE (id,active_run_id) IN (SELECT campaign_id,id FROM updated)`, data, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("run statistics not acknowledged")
	}
	return nil
}

func (s *CampaignStore) UpdateTrafficStats(ctx context.Context, id string, stats model.ExecutionStats) error {
	data, err := json.Marshal(stats)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE campaigns SET traffic_stats=$1 WHERE id=$2`, data, id)
	return err
}

type campaignRunRow struct {
	Build            []byte               `db:"build_info"`
	SourceRunID      string               `db:"source_run_id"`
	InputsRetained   bool                 `db:"inputs_retained"`
	InputsExpireAt   *time.Time           `db:"inputs_expire_at"`
	ID               string               `db:"id"`
	CampaignID       string               `db:"campaign_id"`
	Status           model.CampaignStatus `db:"status"`
	CreatedAt        time.Time            `db:"created_at"`
	StartedAt        *time.Time           `db:"started_at"`
	FinishedAt       *time.Time           `db:"finished_at"`
	Seed             int64                `db:"seed"`
	ConfigVersion    int                  `db:"config_version"`
	AlgorithmVersion string               `db:"algorithm_version"`
	CorpusSHA256     string               `db:"corpus_sha256"`
	RecordingIDs     []byte               `db:"recording_ids"`
	TestsDone        int                  `db:"tests_done"`
	FindingsN        int                  `db:"findings_total"`
	ObservedFindings int                  `db:"observed_findings"`
	Execution        []byte               `db:"execution_stats"`
	CompletionReason string               `db:"completion_reason"`
}

const runColumns = `build_info,source_run_id,
 EXISTS(SELECT 1 FROM campaign_run_inputs i WHERE i.run_id=campaign_runs.id AND i.expires_at>statement_timestamp()) AS inputs_retained,
 (SELECT expires_at FROM campaign_run_inputs i WHERE i.run_id=campaign_runs.id) AS inputs_expire_at,
 id,campaign_id,status,created_at,started_at,finished_at,seed,config_version,algorithm_version,corpus_sha256,recording_ids,tests_done,findings_total,execution_stats,completion_reason,(SELECT count(*) FROM finding_occurrences o WHERE o.run_id=campaign_runs.id) AS observed_findings`

func (r campaignRunRow) model() (model.CampaignRun, error) {
	v := model.CampaignRun{SourceRunID: r.SourceRunID, InputsRetained: r.InputsRetained, InputsExpireAt: r.InputsExpireAt, ID: r.ID, CampaignID: r.CampaignID, Status: r.Status, CreatedAt: r.CreatedAt, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, Seed: r.Seed, ConfigVersion: r.ConfigVersion, AlgorithmVersion: r.AlgorithmVersion, CorpusSHA256: r.CorpusSHA256, TestsDone: r.TestsDone, FindingsN: r.FindingsN, ObservedFindings: r.ObservedFindings, CompletionReason: r.CompletionReason, RecordingIDs: []string{}}
	var build *model.BuildInfo
	if len(r.Build) > 0 {
		if err := json.Unmarshal(r.Build, &build); err != nil {
			return v, err
		}
	}
	v.Build = model.CopyBuildInfo(build)
	if err := json.Unmarshal(r.RecordingIDs, &v.RecordingIDs); err != nil {
		return v, fmt.Errorf("decode run recordings: %w", err)
	}
	if err := json.Unmarshal(r.Execution, &v.Execution); err != nil {
		return v, fmt.Errorf("decode run statistics: %w", err)
	}
	return v, nil
}
func (s *CampaignStore) ListRuns(ctx context.Context, campaign string, limit, offset int) ([]model.CampaignRun, error) {
	limit = max(1, min(limit, 50))
	var rows []campaignRunRow
	if err := s.db.SelectContext(ctx, &rows, `SELECT `+runColumns+` FROM campaign_runs WHERE campaign_id=$1 ORDER BY created_at DESC,id DESC LIMIT $2 OFFSET $3`, campaign, limit, offset); err != nil {
		return nil, err
	}
	out := make([]model.CampaignRun, 0, len(rows))
	for _, r := range rows {
		v, err := r.model()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}
func (s *CampaignStore) GetRun(ctx context.Context, campaign, id string) (*model.CampaignRun, error) {
	var row campaignRunRow
	err := s.db.GetContext(ctx, &row, `SELECT `+runColumns+` FROM campaign_runs WHERE campaign_id=$1 AND id=$2`, campaign, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v, err := row.model()
	return &v, err
}

// A repeated signature remains one finding, with a separate observation in each run.
func (s *FindingStore) ObserveRunFinding(ctx context.Context, run, campaign, signature string) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	_, err := s.db.ExecContext(ctx, `INSERT INTO finding_occurrences(run_id,finding_id,campaign_id)
 SELECT r.id,f.id,r.campaign_id FROM campaign_runs r JOIN findings f ON f.campaign_id=r.campaign_id
 WHERE r.id=$1 AND r.campaign_id=$2 AND f.signature=$3 ON CONFLICT DO NOTHING`, run, campaign, signature)
	return err
}

func (s *CampaignStore) FindingOccurrences(ctx context.Context, id string, limit, offset int) ([]model.FindingOccurrence, error) {
	limit = max(1, min(limit, 50))
	rows := []model.FindingOccurrence{}
	err := s.db.SelectContext(ctx, &rows, `SELECT run_id,campaign_id,finding_id,first_seen_at FROM finding_occurrences WHERE finding_id=$1 ORDER BY first_seen_at DESC,run_id DESC LIMIT $2 OFFSET $3`, id, limit, offset)
	return rows, err
}

// IDs are strings with no unsupported JSON values.
func mustRecordingIDs(ids []string) []byte { data, _ := json.Marshal(ids); return data }
