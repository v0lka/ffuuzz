package db

import (
	"context"
	"database/sql"
	"errors"
)

// ErrLegacyAnalysisTooLarge requires an explicit data decision before upgrading.
var ErrLegacyAnalysisTooLarge = errors.New("legacy LLM analysis exceeds the history limit; export or explicitly revise stored analysis before upgrading")

// The size includes the final migration-022 envelope, including its UUID.
const legacyAnalysisSizeQuery = `SELECT EXISTS(SELECT 1 FROM findings f
 WHERE f.llm_analysis IS NOT NULL AND f.llm_analysis<>'null'::jsonb AND
 octet_length(jsonb_build_object('id','00000000-0000-0000-0000-000000000000'::uuid,
 'finding_id',f.id,'status','succeeded','started_at',f.created_at,
 'evidence_schema_version',0,'input_sha256','','prompt_version','legacy/unknown',
 'model_requested','unknown','model_used',COALESCE(f.llm_analysis->>'model_used','unknown'),
 'analysis',f.llm_analysis)::text)>524288)`

func preflightLearningHistory(ctx context.Context, pool *sql.DB) error {
	// Fresh schemas have no migration ledger; inspect existing state without creating one.
	var exists bool
	if err := pool.QueryRowContext(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return nil
	}
	var version int64
	var dirty bool
	err := pool.QueryRowContext(ctx, `SELECT version,dirty FROM schema_migrations`).Scan(&version, &dirty)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Dirty schemas use migrate's recovery contract; earlier schemas have no result column.
	if dirty || version < 7 || version >= 22 {
		return nil
	}
	var incompatible bool
	if err := pool.QueryRowContext(ctx, legacyAnalysisSizeQuery).Scan(&incompatible); err != nil {
		return err
	}
	if incompatible {
		return ErrLegacyAnalysisTooLarge
	}
	return nil
}
