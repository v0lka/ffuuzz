package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
)

type CampaignStore struct {
	db     *sqlx.DB
	logger zerolog.Logger
}

// NewCampaignStore creates a CampaignStore backed by the given database connection.
func NewCampaignStore(db *sqlx.DB, logger zerolog.Logger) *CampaignStore {
	return &CampaignStore{db: db, logger: logger}
}

type campaignRow struct {
	RecordingIDs   pq.StringArray `db:"recording_ids"`
	ActiveRunID    sql.NullString `db:"active_run_id"`
	TrafficStats   []byte         `db:"traffic_stats"`
	ID             string         `db:"id"`
	Name           string         `db:"name"`
	Status         string         `db:"status"`
	CreatedAt      time.Time      `db:"created_at"`
	UpdatedAt      time.Time      `db:"updated_at"`
	StartedAt      sql.NullTime   `db:"started_at"`
	FinishedAt     sql.NullTime   `db:"finished_at"`
	Config         []byte         `db:"config"`
	TestsDone      int64          `db:"tests_done"`
	RunTestsStart  int64          `db:"run_tests_start"`
	FindingsTotal  int            `db:"findings_total"`
	ExecutionStats []byte         `db:"execution_stats"`
}

func (r campaignRow) toModel(logger zerolog.Logger) (model.Campaign, error) {
	c := model.Campaign{
		ID:            r.ID,
		ActiveRunID:   r.ActiveRunID.String,
		Name:          r.Name,
		Status:        model.CampaignStatus(r.Status),
		CreatedAt:     r.CreatedAt,
		UpdatedAt:     r.UpdatedAt,
		RecordingIDs:  []string(r.RecordingIDs),
		TestsDone:     r.TestsDone,
		RunTestsStart: r.RunTestsStart,
		FindingsN:     r.FindingsTotal,
		Progress: &model.CampaignProgress{
			TestsDone:     r.TestsDone,
			FindingsTotal: r.FindingsTotal,
		},
	}
	if r.StartedAt.Valid {
		c.StartedAt = &r.StartedAt.Time
	}
	if r.FinishedAt.Valid {
		c.FinishedAt = &r.FinishedAt.Time
	}
	var err error
	if c.Config, err = decodeCampaignConfig(r.Config); err != nil {
		return model.Campaign{}, err
	}
	if len(r.TrafficStats) > 0 {
		if err := json.Unmarshal(r.TrafficStats, &c.Traffic); err != nil {
			return model.Campaign{}, fmt.Errorf("decode traffic stats: %w", err)
		}
	}
	if len(r.ExecutionStats) > 0 {
		if err := json.Unmarshal(r.ExecutionStats, &c.Execution); err != nil {
			logger.Warn().Err(err).Str("campaign_id", r.ID).Msg("unmarshal execution stats failed")
			// Optional legacy measurements may be unavailable, never partially valid.
			c.Execution = model.ExecutionStats{}
		}
	}
	return c, nil
}

// JSONB checks JSON syntax, not Go field types. Never expose partial settings.
func decodeCampaignConfig(data []byte) (model.CampaignConfig, error) {
	var config model.CampaignConfig
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return config, fmt.Errorf("decode campaign config: expected an object")
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return model.CampaignConfig{}, fmt.Errorf("decode campaign config: %w", err)
	}
	return config, nil
}

// Create inserts a new campaign and its recording links.
func (s *CampaignStore) Create(ctx context.Context, c model.Campaign) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	_, err := s.createCampaign(ctx, c, func(tx *sqlx.Tx) (int, error) {
		return len(c.RecordingIDs), linkCampaignRecordings(ctx, tx, c.ID, c.RecordingIDs)
	})
	return err
}

// Both creation paths commit campaign metadata and all seed links together.
func (s *CampaignStore) createCampaign(ctx context.Context, c model.Campaign, link func(*sqlx.Tx) (int, error)) (int, error) {
	cfgJSON, err := json.Marshal(c.Config)
	if err != nil {
		return 0, fmt.Errorf("marshal config: %w", err)
	}
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after commit returns sql.ErrTxDone
	_, err = tx.ExecContext(ctx, `
		INSERT INTO campaigns (id, name, status, created_at, updated_at, config)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		c.ID, c.Name, string(c.Status), c.CreatedAt, c.UpdatedAt, cfgJSON)
	if err != nil {
		return 0, fmt.Errorf("insert campaign: %w", err)
	}
	n, err := link(tx)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return n, nil
}

// Create and edit use the same explicit seed-link insertion and error contract.
func linkCampaignRecordings(ctx context.Context, tx *sqlx.Tx, id string, recordingIDs []string) error {
	for _, rid := range recordingIDs {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO campaign_recordings (campaign_id, recording_id) VALUES ($1, $2)`,
			id, rid); err != nil {
			return fmt.Errorf("link recording %s: %w", rid, err)
		}
	}
	return nil
}

const campaignReadQuery = `SELECT id, name, status, created_at, updated_at,
 started_at, finished_at, config, tests_done, findings_total, execution_stats,
 run_tests_start, active_run_id, traffic_stats FROM campaigns`

// One statement shares an MVCC snapshot; the inner selection bounds relationship
// lookups to returned campaigns, including pages with a large offset.
func campaignSnapshotQuery(selection string) string {
	return `SELECT c.*,
 ARRAY(SELECT cr.recording_id::text FROM campaign_recordings cr
       WHERE cr.campaign_id=c.id ORDER BY cr.recording_id) AS recording_ids
 FROM (` + selection + `) AS c`
}

// GetByID returns campaign settings and recording links from one committed version.
func (s *CampaignStore) GetByID(ctx context.Context, id string) (_ *model.Campaign, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var row campaignRow
	err := s.db.GetContext(ctx, &row, campaignSnapshotQuery(campaignReadQuery+` WHERE id = $1`), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("get campaign: %w", err)
	}

	c, err := row.toModel(s.logger)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// List returns campaigns with optional status filter and pagination.
func (s *CampaignStore) List(ctx context.Context, statusFilter string, limit, offset int) (_ []model.Campaign, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if limit <= 0 {
		limit = 50
	}

	var rows []campaignRow
	var err error

	if statusFilter != "" {
		err = s.db.SelectContext(ctx, &rows,
			campaignSnapshotQuery(campaignReadQuery+` WHERE status = $1 ORDER BY created_at DESC, id DESC LIMIT $2 OFFSET $3`)+` ORDER BY c.created_at DESC, c.id DESC`,
			statusFilter, limit, offset)
	} else {
		err = s.db.SelectContext(ctx, &rows,
			campaignSnapshotQuery(campaignReadQuery+` ORDER BY created_at DESC, id DESC LIMIT $1 OFFSET $2`)+` ORDER BY c.created_at DESC, c.id DESC`,
			limit, offset)
	}
	if err != nil {
		return nil, fmt.Errorf("list campaigns: %w", err)
	}

	result := make([]model.Campaign, len(rows))
	for i, r := range rows {
		result[i], err = r.toModel(s.logger)
		if err != nil {
			return nil, err
		}
	}

	return result, nil
}

// UpdateStatus atomically transitions a campaign status. Returns false if the current
// status did not match oldStatus (optimistic lock).
func (s *CampaignStore) UpdateStatus(ctx context.Context, id string, oldStatus, newStatus model.CampaignStatus) (_ bool, storageErr error) {
	defer normalizeStorageError(&storageErr)
	now := time.Now().UTC()
	var res sql.Result
	var err error

	switch {
	case newStatus.CanStop():
		res, err = s.db.ExecContext(ctx,
			`UPDATE campaigns SET status=$1, updated_at=$2, started_at=$3, finished_at=NULL, run_tests_start=CASE WHEN status='STARTING' THEN run_tests_start ELSE tests_done END WHERE id=$4 AND status=$5`,
			string(newStatus), now, now, id, string(oldStatus))
	case newStatus.Terminal():
		res, err = s.db.ExecContext(ctx,
			`UPDATE campaigns SET status=$1, updated_at=$2, finished_at=$3 WHERE id=$4 AND status=$5`,
			string(newStatus), now, now, id, string(oldStatus))
	default:
		res, err = s.db.ExecContext(ctx,
			`UPDATE campaigns SET status=$1, updated_at=$2 WHERE id=$3 AND status=$4`,
			string(newStatus), now, id, string(oldStatus))
	}
	if err != nil {
		return false, fmt.Errorf("update status: %w", err)
	}
	n, raErr := res.RowsAffected()
	if raErr != nil {
		return false, fmt.Errorf("acknowledge campaign transition: %w", raErr)
	}
	return n > 0, nil
}

// IncrementTests counts completed cases; findings are counted by atomic publication.
func (s *CampaignStore) IncrementTests(ctx context.Context, id string, testsDelta int) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	_, err := s.db.ExecContext(ctx,
		`UPDATE campaigns SET tests_done = tests_done + $1, updated_at = $2 WHERE id = $3`,
		testsDelta, time.Now().UTC(), id)
	if err != nil {
		return fmt.Errorf("increment stats: %w", err)
	}
	return nil
}

// CreateWithFilter atomically creates a campaign and populates it with recordings matching
// the given filter. Returns the number of linked recordings. If no recordings match, the
// transaction is rolled back and an error is returned.
func (s *CampaignStore) CreateWithFilter(ctx context.Context, c model.Campaign, scheme, host string, port int, pathPrefix string) (_ int, storageErr error) {
	defer normalizeStorageError(&storageErr)
	return s.createCampaign(ctx, c, func(tx *sqlx.Tx) (int, error) {
		n, err := addCampaignRecordings(ctx, tx, c.ID, scheme, host, port, pathPrefix)
		if err == nil && n == 0 {
			err = model.ErrNoMatchingRecordings
		}
		return n, err
	})
}

// AddRecordingsByFilter adds recordings matching the given origin and optional path prefix
// to a campaign. Duplicates are silently skipped. Returns the number of newly added recordings.
func (s *CampaignStore) AddRecordingsByFilter(ctx context.Context, campaignID, scheme, host string, port int, pathPrefix string) (_ int, storageErr error) {
	defer normalizeStorageError(&storageErr)
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after commit returns sql.ErrTxDone
	if err := lockEditableCampaign(ctx, tx, campaignID); err != nil {
		return 0, err
	}
	added, err := addCampaignRecordings(ctx, tx, campaignID, scheme, host, port, pathPrefix)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return added, nil
}

// Match the storage triggers' lock order: quota first, campaign second. This
// serializes seed/config writes with lifecycle UPDATEs without deadlocking them.
func lockEditableCampaign(ctx context.Context, tx *sqlx.Tx, id string) error {
	if _, err := tx.ExecContext(ctx, "SELECT id FROM storage_budget WHERE id FOR UPDATE"); err != nil {
		return err
	}
	var status model.CampaignStatus
	if err := tx.GetContext(ctx, &status, "SELECT status FROM campaigns WHERE id=$1 FOR UPDATE", id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return model.ErrCampaignNotFound
		}
		return fmt.Errorf("lock campaign: %w", err)
	}
	if !status.CanEdit() {
		return model.ErrCampaignNotEditable
	}
	return nil
}

// Creation and later additions use identical origin/prefix matching and dedup.
func addCampaignRecordings(ctx context.Context, tx *sqlx.Tx, id, scheme, host string, port int, pathPrefix string) (int, error) {
	var res sql.Result
	var err error
	if pathPrefix != "" {
		res, err = tx.ExecContext(ctx, `
			INSERT INTO campaign_recordings (campaign_id, recording_id)
			SELECT $1, r.id FROM recordings r
			WHERE r.target_scheme = $2 AND r.target_host = $3 AND r.target_port = $4
			  AND r.target_path LIKE $5 ESCAPE '\'
			ON CONFLICT (campaign_id, recording_id) DO NOTHING`,
			id, scheme, host, port, escapeLikePrefix(pathPrefix)+"%")
	} else {
		res, err = tx.ExecContext(ctx, `
			INSERT INTO campaign_recordings (campaign_id, recording_id)
			SELECT $1, r.id FROM recordings r
			WHERE r.target_scheme = $2 AND r.target_host = $3 AND r.target_port = $4
			ON CONFLICT (campaign_id, recording_id) DO NOTHING`,
			id, scheme, host, port)
	}
	if err != nil {
		return 0, fmt.Errorf("add recordings by filter: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count recording links: %w", err)
	}
	return int(n), nil
}

const campaignRecordingIDsQuery = `SELECT recording_id FROM campaign_recordings WHERE campaign_id=$1 ORDER BY recording_id`

// Update writes only supplied fields and checks their revisions under the row lock.
func (s *CampaignStore) Update(ctx context.Context, id string, updatedAt time.Time, edit model.CampaignEdit) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	// Build the statement before taking the write locks.
	query := `UPDATE campaigns SET updated_at=$2`
	args := []any{id, updatedAt}
	if edit.Name != nil {
		args = append(args, *edit.Name)
		query += fmt.Sprintf(", name=$%d", len(args))
	}
	if edit.Config != nil {
		config, err := json.Marshal(edit.Config)
		if err != nil {
			return fmt.Errorf("marshal config: %w", err)
		}
		args = append(args, config)
		query += fmt.Sprintf(", config=$%d", len(args))
	}

	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after commit returns sql.ErrTxDone

	if err := lockEditableCampaign(ctx, tx, id); err != nil {
		return err
	}
	if edit.ExpectedConfigRevision != nil {
		var saved []byte
		if err := tx.GetContext(ctx, &saved, `SELECT config FROM campaigns WHERE id=$1`, id); err != nil {
			return fmt.Errorf("read locked config: %w", err)
		}
		config, err := decodeCampaignConfig(saved)
		if err != nil {
			return err
		}
		revision, err := config.Revision()
		if err != nil {
			return err
		}
		if revision != *edit.ExpectedConfigRevision {
			return model.ErrCampaignConfigChanged
		}
	}
	if edit.ExpectedRecordingRevision != nil {
		var current []string
		if err := tx.SelectContext(ctx, &current, campaignRecordingIDsQuery, id); err != nil {
			return fmt.Errorf("read locked recording selection: %w", err)
		}
		if model.CampaignRecordingRevision(current) != *edit.ExpectedRecordingRevision {
			return model.ErrCampaignRecordingsChanged
		}
	}
	if _, err := tx.ExecContext(ctx, query+` WHERE id=$1`, args...); err != nil {
		return fmt.Errorf("update campaign: %w", err)
	}

	// Remove obsolete links before inserting new ones so removals can free quota.
	if edit.RecordingIDs != nil {
		ids := pq.StringArray(*edit.RecordingIDs)
		if ids == nil {
			ids = pq.StringArray{}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM campaign_recordings WHERE campaign_id=$1 AND NOT (recording_id=ANY($2::uuid[]))`, id, ids); err != nil {
			return fmt.Errorf("delete recording links: %w", err)
		}
		if len(ids) > 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO campaign_recordings (campaign_id, recording_id)
 SELECT $1, requested.id FROM unnest($2::uuid[]) AS requested(id)
 WHERE NOT EXISTS (SELECT 1 FROM campaign_recordings WHERE campaign_id=$1 AND recording_id=requested.id)`, id, ids); err != nil {
				return fmt.Errorf("insert recording links: %w", err)
			}
		}
	}
	return tx.Commit()
}

// UpdateExecutionStats persists a complete snapshot without changing legacy test/finding counters.
func (s *CampaignStore) UpdateExecutionStats(ctx context.Context, id string, stats model.ExecutionStats) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	data, err := json.Marshal(stats)
	if err != nil {
		return fmt.Errorf("marshal execution stats: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `UPDATE campaigns SET execution_stats=$1, updated_at=$2 WHERE id=$3`, data, time.Now().UTC(), id)
	if err != nil {
		return fmt.Errorf("update execution stats: %w", err)
	}
	return nil
}
