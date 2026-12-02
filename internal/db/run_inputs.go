package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"ffuuzz/internal/model"
	"github.com/jmoiron/sqlx"
)

// One transaction publishes the digest, plan and exact ordered corpus before target traffic.
func (s *CampaignStore) SaveRunInputs(ctx context.Context, id, digest string, plan json.RawMessage, visit func(func(model.RecordingSession) error) error) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if len(plan) == 0 {
		plan = json.RawMessage("null")
	}
	if len(plan) > 64<<10 || !json.Valid(plan) {
		return errors.New("invalid saved mutation plan")
	}
	decoded, err := hex.DecodeString(digest)
	if err != nil || len(decoded) != sha256.Size || hex.EncodeToString(decoded) != digest || visit == nil {
		return errors.New("invalid saved corpus")
	}
	// Publication must observe commits made by other preparations while staging.
	tx, err := s.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// Read immutable settings without holding either the run or quota row during preparation.
	var config []byte
	if err = tx.GetContext(ctx, &config, `SELECT config FROM campaign_runs WHERE id=$1 AND status='STARTING'`, id); err != nil {
		return err
	}
	var cfg model.CampaignConfig
	if err = json.Unmarshal(config, &cfg); err != nil {
		return err
	}
	duration, err := cfg.Reproducibility.Duration()
	if err != nil || duration == 0 {
		return errors.New("run input retention is disabled")
	}
	if cfg.Mutations.LLM.Enabled && string(plan) == "null" {
		return errors.New("saved LLM plan is required")
	}
	// Retried acknowledgements do not upload an already saved corpus again.
	if exists, err := matchRunInputs(ctx, tx, id, digest, plan); err != nil {
		return err
	} else if exists {
		return tx.Commit()
	}
	if err := stageRunInputs(ctx, tx, digest, visit); err != nil {
		return err
	}

	// Preserve quota-first lock ordering and reject a run stopped during staging.
	if _, err = tx.ExecContext(ctx, "SELECT id FROM storage_budget WHERE id FOR UPDATE"); err != nil {
		return err
	}
	var current string
	if err = tx.GetContext(ctx, &current, `SELECT id FROM campaign_runs WHERE id=$1 AND status='STARTING' FOR UPDATE`, id); err != nil {
		return err
	}
	// Concurrent preparations serialize publication and never replace a committed archive.
	if exists, err := matchRunInputs(ctx, tx, id, digest, plan); err != nil {
		return err
	} else if exists {
		return tx.Commit()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO campaign_run_inputs(run_id,version,expires_at,corpus_sha256,plan) VALUES($1,$2,$3,$4,$5)`, id, model.CampaignRunInputVersion, time.Now().UTC().Add(duration), digest, plan)
	if err != nil {
		return err
	}
	// One statement accounts all payload rows; any quota or owner error rolls back everything.
	if _, err = tx.ExecContext(ctx, `INSERT INTO campaign_run_input_sessions(run_id,ordinal,payload) SELECT $1,ordinal,payload FROM pg_temp.ffuuzz_prepared_run_inputs`, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE campaign_runs SET corpus_sha256=$2 WHERE id=$1 AND status='STARTING'`, id, digest); err != nil {
		return err
	}
	return tx.Commit()
}

// A matching committed identity preserves its original retention deadline.
func matchRunInputs(ctx context.Context, tx *sqlx.Tx, id, digest string, plan json.RawMessage) (bool, error) {
	var matches bool
	err := tx.GetContext(ctx, &matches, `SELECT corpus_sha256=$2 AND plan=$3::jsonb AND version=$4 FROM campaign_run_inputs WHERE run_id=$1`, id, digest, plan, model.CampaignRunInputVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !matches {
		return false, errors.New("saved run inputs differ")
	}
	return true, nil
}

// Reads observe one MVCC snapshot; expiration and bounds are checked before payload loading.
func (s *CampaignStore) ReadRunInputs(ctx context.Context, campaign, id string, limits model.StorageLimits, visit func(model.RecordingSession) error) (_ *model.CampaignRunInputs, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if err := limits.Validate(); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	out := &model.CampaignRunInputs{}
	var config, ids, build []byte
	err = tx.QueryRowxContext(ctx, `SELECT r.id,r.campaign_id,r.seed,r.config_version,r.algorithm_version,r.config,r.recording_ids,r.corpus_sha256,r.build_info,i.version,i.expires_at,i.plan
 FROM campaign_runs r JOIN campaign_run_inputs i ON i.run_id=r.id
 WHERE r.id=$1 AND r.campaign_id=$2 AND r.status IN ('STOPPED','FINISHED','FAILED') AND i.expires_at>statement_timestamp()
 AND r.corpus_sha256=i.corpus_sha256`, id, campaign).Scan(&out.Run.ID, &out.Run.CampaignID, &out.Run.Seed, &out.Run.ConfigVersion, &out.Run.AlgorithmVersion, &config, &ids, &out.Run.CorpusSHA256, &build, &out.Version, &out.ExpiresAt, &out.Plan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, model.ErrRunInputsUnavailable
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(config, &out.Run.Config); err != nil {
		return nil, err
	}
	if err = json.Unmarshal(ids, &out.Run.RecordingIDs); err != nil {
		return nil, err
	}
	// Saved inputs carry the producer identity used by compatibility diagnostics.
	if err = json.Unmarshal(build, &out.Run.Build); err != nil {
		return nil, err
	}
	out.Run.Build = model.CopyBuildInfo(out.Run.Build)
	if out.Version != model.CampaignRunInputVersion {
		return nil, model.ErrIncompatibleRun
	}
	if visit != nil {
		var bytes, count int64
		if err = tx.QueryRowxContext(ctx, `SELECT COALESCE(sum(octet_length(payload)),0),count(*) FROM campaign_run_input_sessions WHERE run_id=$1`, id).Scan(&bytes, &count); err != nil {
			return nil, err
		}
		if bytes > limits.CorpusBytes || count > int64(limits.CorpusExchanges) {
			return nil, model.ErrStorageLimit
		}
		rows, err := tx.QueryxContext(ctx, `SELECT ordinal,payload FROM campaign_run_input_sessions WHERE run_id=$1 ORDER BY ordinal`, id)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		hash := sha256.New()
		ordinal, exchanges := 0, 0
		for rows.Next() {
			var position int
			var payload []byte
			if err := rows.Scan(&position, &payload); err != nil {
				return nil, err
			}
			if position != ordinal {
				return nil, errors.New("invalid retained corpus order")
			}
			sum := sha256.Sum256(payload)
			_, _ = hash.Write(sum[:])
			var session model.RecordingSession
			if err := json.Unmarshal(payload, &session); err != nil {
				return nil, err
			}
			exchanges += len(session.Entries)
			if exchanges > limits.CorpusExchanges {
				return nil, model.ErrStorageLimit
			}
			if err := visit(session); err != nil {
				return nil, err
			}
			ordinal++
		}
		if err = rows.Err(); err != nil {
			return nil, err
		}
		if ordinal == 0 || hex.EncodeToString(hash.Sum(nil)) != out.Run.CorpusSHA256 {
			return nil, errors.New("retained corpus integrity check failed")
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// Deletion is idempotent and removes payload rows through the parent foreign key.
func (s *CampaignStore) DeleteRunInputs(ctx context.Context, campaign, id string) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	_, err := s.db.ExecContext(ctx, `DELETE FROM campaign_run_inputs i USING campaign_runs r WHERE i.run_id=r.id AND r.campaign_id=$1 AND r.id=$2`, campaign, id)
	return err
}

// Expired secrets are physically removed in bounded, quota-accounted batches.
func (s *CampaignStore) PurgeExpiredRunInputs(ctx context.Context) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	for {
		n, err := maintenanceBatch(ctx, s.db, false, func(tx *sqlx.Tx) (int64, error) {
			// Expired inputs are already unreadable; reclaim one run in bounded payload chunks.
			var id string
			if err := tx.GetContext(ctx, &id, `SELECT run_id FROM campaign_run_inputs WHERE expires_at<=statement_timestamp() ORDER BY expires_at,run_id LIMIT 1`); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return 0, nil
				}
				return 0, err
			}
			result, err := tx.ExecContext(ctx, `WITH candidates AS MATERIALIZED (
 SELECT ordinal,octet_length(payload) AS bytes FROM campaign_run_input_sessions WHERE run_id=$1 ORDER BY ordinal LIMIT $2
), bounded AS (
 SELECT ordinal,sum(bytes) OVER (ORDER BY ordinal) AS total,row_number() OVER (ORDER BY ordinal) AS position FROM candidates
)
DELETE FROM campaign_run_input_sessions s USING bounded b
 WHERE s.run_id=$1 AND s.ordinal=b.ordinal AND (b.total<=$3 OR b.position=1)`, id, maintenanceBatchRows, maintenanceBatchBytes)
			if err != nil {
				return 0, err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return 0, err
			}
			// Remove the manifest only after its last payload row, avoiding a large FK cascade.
			result, err = tx.ExecContext(ctx, `DELETE FROM campaign_run_inputs WHERE run_id=$1 AND NOT EXISTS(SELECT 1 FROM campaign_run_input_sessions WHERE run_id=$1)`, id)
			if err != nil {
				return 0, err
			}
			headers, err := result.RowsAffected()
			return n + headers, err
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
	}
}
