package db

import (
	"context"
	"fmt"

	"github.com/lib/pq"
)

// Partitioning is explicit offline maintenance, never an automatic startup DDL.
// A small identity registry preserves globally unique finding IDs and artifact FKs.
type FindingsLayout struct {
	Partitioned bool  `json:"partitioned" db:"partitioned"`
	Partitions  int   `json:"partitions" db:"partitions"`
	Findings    int64 `json:"findings" db:"findings"`
}

func (d *Database) FindingsLayout(ctx context.Context) (_ *FindingsLayout, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var out FindingsLayout
	if err := d.DB.GetContext(ctx, &out, `SELECT c.relkind='p' AS partitioned,
 (SELECT count(*) FROM pg_inherits WHERE inhparent=c.oid) AS partitions,
 (SELECT count(*) FROM findings) AS findings
 FROM pg_class c WHERE c.oid='findings'::regclass`); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetFindingsPartitioning copies and verifies every row in one rollbackable
// transaction. Unknown triggers, unique indexes or external dependents fail closed.
func (d *Database) SetFindingsPartitioning(ctx context.Context, enabled bool) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	tx, err := d.DB.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var owner bool
	if err := tx.GetContext(ctx, &owner, `SELECT pg_try_advisory_xact_lock(7621766629001)`); err != nil {
		return fmt.Errorf("acquire findings layout lock: %w", err)
	}
	if !owner {
		return fmt.Errorf("stop the FFUUZZ runtime before changing the findings layout")
	}
	if _, err := tx.ExecContext(ctx, `SET LOCAL lock_timeout='5s'`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `LOCK TABLE artifacts, findings IN ACCESS EXCLUSIVE MODE`); err != nil {
		return err
	}
	var current bool
	if err := tx.GetContext(ctx, &current, `SELECT relkind='p' FROM pg_class WHERE oid='findings'::regclass`); err != nil {
		return err
	}
	if current == enabled {
		return tx.Commit()
	}
	var unexpected int
	if err := tx.GetContext(ctx, &unexpected, `SELECT count(*) FROM pg_trigger
 WHERE tgrelid='findings'::regclass AND NOT tgisinternal
 AND tgname NOT IN ('storage_budget_lock','storage_budget_insert','storage_budget_update','storage_budget_delete','ffuuzz_finding_register','ffuuzz_finding_unregister','ffuuzz_no_truncate','runtime_owner_guard','finding_run_identity','finding_run_observation')`); err != nil || unexpected != 0 {
		return fmt.Errorf("findings has unsupported custom triggers")
	}
	var indexes []struct {
		Name       string `db:"name"`
		Definition string `db:"definition"`
		Primary    bool   `db:"primary_index"`
		Unique     bool   `db:"unique_index"`
	}
	if err := tx.SelectContext(ctx, &indexes, `SELECT c.relname AS name,pg_get_indexdef(i.indexrelid) AS definition,
 i.indisprimary AS primary_index,i.indisunique AS unique_index FROM pg_index i
 JOIN pg_class c ON c.oid=i.indexrelid WHERE i.indrelid='findings'::regclass`); err != nil {
		return err
	}
	var foreignKeys []struct {
		Name       string `db:"name"`
		Definition string `db:"definition"`
	}
	if err := tx.SelectContext(ctx, &foreignKeys, `SELECT conname AS name,pg_get_constraintdef(oid) AS definition
 FROM pg_constraint WHERE conrelid='findings'::regclass AND contype='f' AND conname<>'ffuuzz_findings_registry'`); err != nil {
		return err
	}
	// Remove only the known built-in view; DROP without CASCADE protects extensions.
	for _, query := range []string{
		`DROP MATERIALIZED VIEW ffuuzz_dashboard_summary`,
		`ALTER TABLE artifacts DROP CONSTRAINT artifacts_finding_id_fkey`,
		`ALTER TABLE findings RENAME TO ffuuzz_findings_previous`,
	} {
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return err
		}
	}
	for _, index := range indexes {
		if index.Unique && !index.Primary {
			return fmt.Errorf("findings has an unsupported custom unique index")
		}
		if index.Primary {
			if _, err := tx.ExecContext(ctx, `ALTER INDEX `+pq.QuoteIdentifier(index.Name)+` RENAME TO ffuuzz_previous_findings_pkey`); err != nil {
				return err
			}
		}
	}
	query := `CREATE TABLE findings (LIKE ffuuzz_findings_previous INCLUDING DEFAULTS INCLUDING CONSTRAINTS)`
	if enabled {
		query += ` PARTITION BY HASH(campaign_id)`
	}
	if _, err := tx.ExecContext(ctx, query); err != nil {
		return err
	}
	if enabled {
		for _, query := range []string{
			`CREATE TABLE ffuuzz_finding_keys(id UUID PRIMARY KEY,campaign_id UUID NOT NULL REFERENCES campaigns(id),UNIQUE(campaign_id,id))`,
			`INSERT INTO ffuuzz_finding_keys(id,campaign_id) SELECT id,campaign_id FROM ffuuzz_findings_previous`,
			`ALTER TABLE findings ADD PRIMARY KEY(campaign_id,id)`,
			`ALTER TABLE findings ADD CONSTRAINT ffuuzz_findings_registry FOREIGN KEY(campaign_id,id) REFERENCES ffuuzz_finding_keys(campaign_id,id) ON DELETE CASCADE`,
		} {
			if _, err := tx.ExecContext(ctx, query); err != nil {
				return err
			}
		}
		// Fixed hash partitions bound DDL and prune campaign-scoped reads.
		for i := 0; i < 16; i++ {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE findings_p%d PARTITION OF findings FOR VALUES WITH(MODULUS 16,REMAINDER %d)`, i, i)); err != nil {
				return err
			}
		}
	} else if _, err := tx.ExecContext(ctx, `ALTER TABLE findings ADD PRIMARY KEY(id)`); err != nil {
		return err
	}
	for _, key := range foreignKeys {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE findings ADD CONSTRAINT `+pq.QuoteIdentifier(key.Name)+` `+key.Definition); err != nil {
			return err
		}
	}
	// No storage triggers run during the copy: logical quota totals are unchanged.
	if _, err := tx.ExecContext(ctx, `INSERT INTO findings SELECT * FROM ffuuzz_findings_previous`); err != nil {
		return err
	}
	var identical bool
	if err := tx.GetContext(ctx, &identical, `SELECT (SELECT count(*) FROM findings)=(SELECT count(*) FROM ffuuzz_findings_previous)
 AND NOT EXISTS(SELECT to_jsonb(f) FROM ffuuzz_findings_previous f EXCEPT ALL SELECT to_jsonb(f) FROM findings f)`); err != nil || !identical {
		return fmt.Errorf("findings layout copy verification failed")
	}
	target := "findings"
	if enabled {
		target = "ffuuzz_finding_keys"
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE artifacts ADD CONSTRAINT artifacts_finding_id_fkey FOREIGN KEY(finding_id) REFERENCES `+target+`(id) ON DELETE CASCADE`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE ffuuzz_findings_previous`); err != nil {
		return err
	}
	for _, index := range indexes {
		if !index.Primary {
			if _, err := tx.ExecContext(ctx, index.Definition); err != nil {
				return err
			}
		}
	}
	// Restore run attribution after copying; copied observations already exist.
	// PostgreSQL clones these row triggers onto every hash partition as well.
	for _, definition := range []string{
		`CREATE TRIGGER finding_run_identity BEFORE INSERT ON findings FOR EACH ROW EXECUTE FUNCTION ffuuzz_finding_run_identity()`,
		`CREATE TRIGGER finding_run_observation AFTER INSERT ON findings FOR EACH ROW EXECUTE FUNCTION ffuuzz_finding_run_observation()`,
	} {
		if _, err := tx.ExecContext(ctx, definition); err != nil {
			return err
		}
	}
	if enabled {
		for _, query := range []string{
			`CREATE FUNCTION ffuuzz_reject_finding_truncate() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'use DELETE to preserve finding identity and storage accounting'; END $$`,
			`CREATE TRIGGER ffuuzz_no_truncate BEFORE TRUNCATE ON ffuuzz_finding_keys FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_reject_finding_truncate()`,
			`CREATE FUNCTION ffuuzz_register_finding() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN
 INSERT INTO ffuuzz_finding_keys(id,campaign_id) VALUES(NEW.id,NEW.campaign_id) ON CONFLICT(id) DO NOTHING;
 RETURN NEW; END $$`,
			`CREATE FUNCTION ffuuzz_unregister_finding() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN
 DELETE FROM ffuuzz_finding_keys WHERE id=OLD.id AND campaign_id=OLD.campaign_id; RETURN OLD; END $$`,
			`CREATE TRIGGER ffuuzz_finding_register BEFORE INSERT ON findings FOR EACH ROW EXECUTE FUNCTION ffuuzz_register_finding()`,
			`CREATE TRIGGER ffuuzz_finding_unregister AFTER DELETE ON findings FOR EACH ROW EXECUTE FUNCTION ffuuzz_unregister_finding()`,
		} {
			if _, err := tx.ExecContext(ctx, query); err != nil {
				return err
			}
		}
	} else {
		for _, query := range []string{`DROP TABLE ffuuzz_finding_keys`, `DROP FUNCTION ffuuzz_register_finding()`, `DROP FUNCTION ffuuzz_unregister_finding()`} {
			if _, err := tx.ExecContext(ctx, query); err != nil {
				return err
			}
		}
	}
	// Parent statements account routed rows; child statements protect direct SQL.
	tables := []string{"findings"}
	if enabled {
		for i := 0; i < 16; i++ {
			tables = append(tables, fmt.Sprintf("findings_p%d", i))
		}
	}
	for _, table := range tables {
		if enabled {
			if _, err := tx.ExecContext(ctx, `CREATE TRIGGER ffuuzz_no_truncate BEFORE TRUNCATE ON `+pq.QuoteIdentifier(table)+` FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_reject_finding_truncate()`); err != nil {
				return err
			}
		}
		for _, definition := range []string{
			`runtime_owner_guard BEFORE INSERT OR UPDATE OR DELETE ON %s FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_check_runtime_owner()`,
			`storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON %s FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_lock()`,
			`storage_budget_insert AFTER INSERT ON %s REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()`,
			`storage_budget_update AFTER UPDATE ON %s REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()`,
			`storage_budget_delete AFTER DELETE ON %s REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_storage_guard_statement()`,
		} {
			if _, err := tx.ExecContext(ctx, "CREATE TRIGGER "+fmt.Sprintf(definition, pq.QuoteIdentifier(table))); err != nil {
				return err
			}
		}
	}
	if enabled {
		if _, err := tx.ExecContext(ctx, `CREATE TRIGGER runtime_owner_guard BEFORE INSERT OR UPDATE OR DELETE ON ffuuzz_finding_keys FOR EACH STATEMENT EXECUTE FUNCTION ffuuzz_check_runtime_owner()`); err != nil {
			return err
		}
	}
	if !enabled {
		if _, err := tx.ExecContext(ctx, `DROP FUNCTION ffuuzz_reject_finding_truncate()`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE MATERIALIZED VIEW ffuuzz_dashboard_summary AS
 SELECT TRUE AS id,statement_timestamp() AS as_of,
 (SELECT count(*) FROM recordings) AS recordings,(SELECT count(*) FROM campaigns) AS campaigns,
 (SELECT count(*) FROM campaigns WHERE status='RUNNING') AS active_campaigns,
 (SELECT count(*) FROM findings) AS findings WITH NO DATA;
 CREATE UNIQUE INDEX ffuuzz_dashboard_summary_identity ON ffuuzz_dashboard_summary(id)`); err != nil {
		return err
	}
	return tx.Commit()
}
