package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"ffuuzz/internal/model"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

// Control settlement never waits for the evidence connection pool or quota lock.
type BrowserCaptureStore struct {
	db, control *sqlx.DB
	recordings  *RecordingStore
}

func (d *Database) NewBrowserCaptureStore() *BrowserCaptureStore {
	return &BrowserCaptureStore{db: d.DB, control: d.controlDB(), recordings: NewRecordingStore(d.DB, d.logger)}
}

func NewBrowserCaptureStore(d *sqlx.DB) *BrowserCaptureStore {
	return &BrowserCaptureStore{db: d, control: d, recordings: NewRecordingStore(d, zerolog.Nop())}
}

type browserCaptureRow struct {
	ID        string    `db:"id"`
	Config    []byte    `db:"config"`
	CreatedAt time.Time `db:"created_at"`
	Status    string    `db:"status"`
	Progress  []byte    `db:"progress"`
	Saved     int64     `db:"saved"`
}

const browserCaptureProjection = `SELECT s.id,s.config,s.created_at,s.status,s.progress,
 (SELECT count(*) FROM browser_capture_recordings r WHERE r.session_id=s.id) AS saved
 FROM browser_capture_sessions s`

func browserCaptureSession(row browserCaptureRow) (*model.BrowserCaptureSession, error) {
	var s model.BrowserCaptureSession
	if err := json.Unmarshal(row.Config, &s.BrowserCaptureConfig); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(row.Progress, &s.BrowserCaptureProgress); err != nil {
		return nil, err
	}
	if s.ID != row.ID {
		return nil, errors.New("browser capture identity mismatch")
	}
	s.CreatedAt = row.CreatedAt
	s.Status = row.Status
	s.Stats.Saved = row.Saved
	return &s, nil
}

// Creation is idempotent by immutable session identity, including a lost commit ACK.
func (s *BrowserCaptureStore) Create(ctx context.Context, in model.BrowserCaptureSession) (_ *model.BrowserCaptureSession, _ bool, storageErr error) {
	defer normalizeStorageError(&storageErr)
	config, err := json.Marshal(in.BrowserCaptureConfig)
	if err != nil {
		return nil, false, err
	}
	progress, err := json.Marshal(in.BrowserCaptureProgress)
	if err != nil {
		return nil, false, err
	}
	result, err := s.control.ExecContext(ctx, `INSERT INTO browser_capture_sessions(id,config,created_at,status,progress)
 VALUES($1,$2,$3,$4,$5) ON CONFLICT(id) DO NOTHING`, in.ID, config, in.CreatedAt, in.Status, progress)
	if err != nil {
		return nil, false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	var row browserCaptureRow
	if err = s.control.GetContext(ctx, &row, browserCaptureProjection+` WHERE s.id=$1`, in.ID); err != nil {
		return nil, false, err
	}
	out, err := browserCaptureSession(row)
	return out, n == 1, err
}

func (s *BrowserCaptureStore) Get(ctx context.Context, id string) (*model.BrowserCaptureSession, error) {
	return browserCaptureByID(ctx, s.db, id)
}

// Lifecycle readbacks share the reserved pool used by control writes.
func (s *BrowserCaptureStore) GetForSettlement(ctx context.Context, id string) (*model.BrowserCaptureSession, error) {
	return browserCaptureByID(ctx, s.control, id)
}

func browserCaptureByID(ctx context.Context, pool *sqlx.DB, id string) (_ *model.BrowserCaptureSession, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var row browserCaptureRow
	err := pool.GetContext(ctx, &row, browserCaptureProjection+` WHERE s.id=$1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return browserCaptureSession(row)
}

func (s *BrowserCaptureStore) List(ctx context.Context, limit, offset int) (_ model.BrowserCaptureSessionsPage, storageErr error) {
	defer normalizeStorageError(&storageErr)
	page := model.BrowserCaptureSessionsPage{Items: []model.BrowserCaptureSession{}, Limit: limit, Offset: offset}
	if limit < 1 || limit > 50 || offset < 0 || offset > 1000000 {
		return page, errors.New("invalid browser capture pagination")
	}
	var rows []browserCaptureRow
	if err := s.db.SelectContext(ctx, &rows, browserCaptureProjection+` ORDER BY s.created_at DESC,s.id DESC LIMIT $1 OFFSET $2`, limit+1, offset); err != nil {
		return page, err
	}
	page.HasMore = len(rows) > limit
	if page.HasMore {
		rows = rows[:limit]
	}
	for _, row := range rows {
		item, err := browserCaptureSession(row)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, *item)
	}
	return page, nil
}

// Recording and provenance commit together; retries cannot append to endpoint baskets.
func (s *BrowserCaptureStore) Append(ctx context.Context, id string, record model.RecordingSession) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if record.Kind != model.RecordingIndependent || record.Source != "proxy" || len(record.Entries) != 1 {
		return errors.New("invalid browser capture recording")
	}
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, `SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
		return err
	}
	var linked string
	err = tx.GetContext(ctx, &linked, `SELECT session_id FROM browser_capture_recordings WHERE id=$1`, record.ID)
	if err == nil {
		if linked != id {
			return errors.New("browser capture recording belongs to another session")
		}
		return tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var status string
	if err = tx.GetContext(ctx, &status, `SELECT status FROM browser_capture_sessions WHERE id=$1 FOR SHARE`, id); err != nil {
		return err
	}
	if status != "starting" && status != "running" && status != "stopping" && status != "flushing" {
		return errors.New("browser capture session is closed")
	}
	inserted, err := s.recordings.upsertRecording(ctx, tx, record)
	if err != nil {
		return err
	}
	if !inserted {
		return errors.New("browser capture recording identity conflict")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO browser_capture_recordings(id,session_id,recording_id,created_at) VALUES($1,$2,$1,$3)`, record.ID, id, record.CreatedAt); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *BrowserCaptureStore) Recordings(ctx context.Context, id string, limit, offset int) (_ model.BrowserCaptureRecordingsPage, storageErr error) {
	defer normalizeStorageError(&storageErr)
	page := model.BrowserCaptureRecordingsPage{Items: []model.BrowserCaptureRecording{}, Limit: limit, Offset: offset}
	if limit < 1 || limit > 50 || offset < 0 || offset > 1000000 {
		return page, errors.New("invalid browser capture pagination")
	}
	rows, err := s.db.QueryxContext(ctx, `SELECT p.id,p.recording_id,p.created_at,LEFT(COALESCE(e.req_method,''),64),LEFT(COALESCE(e.req_path,''),2048),
 COALESCE(r.target_scheme||'://'||CASE WHEN strpos(r.target_host,':')>0 THEN '['||r.target_host||']' ELSE r.target_host END||':'||r.target_port::text,''),
 COALESCE(e.resp_status,0),COALESCE(e.req_body_truncated,false) OR COALESCE(e.resp_body_truncated,false)
 FROM browser_capture_recordings p LEFT JOIN recordings r ON r.id=p.recording_id
 LEFT JOIN exchanges e ON e.recording_id=r.id AND e.seq_order=0
 WHERE p.session_id=$1 ORDER BY p.created_at,p.id LIMIT $2 OFFSET $3`, id, limit+1, offset)
	if err != nil {
		return page, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var item model.BrowserCaptureRecording
		if err := rows.Scan(&item.ID, &item.RecordingID, &item.CreatedAt, &item.Method, &item.Path, &item.Origin, &item.ResponseStatus, &item.BodyTruncated); err != nil {
			return page, err
		}
		page.Items = append(page.Items, item)
	}
	if err = rows.Err(); err != nil {
		return page, err
	}
	page.HasMore = len(page.Items) > limit
	if page.HasMore {
		page.Items = page.Items[:limit]
	}
	return page, nil
}

// Immutable prepaid configuration makes every bounded progress update quota neutral.
func (s *BrowserCaptureStore) Update(ctx context.Context, id string, progress model.BrowserCaptureProgress) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	raw, err := json.Marshal(progress)
	if err != nil {
		return err
	}
	if len(raw) > 4096 {
		return errors.New("browser progress exceeds reserve")
	}
	result, err := s.control.ExecContext(ctx, `UPDATE browser_capture_sessions SET status=$2,progress=$3 WHERE id=$1 AND (status IN ('starting','running','stopping','flushing') OR (status=$2 AND progress=$3::jsonb))`, id, progress.Status, raw)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("browser capture session is already terminal or missing")
	}
	return nil
}

// Restart never adopts processes or replays navigation; accepted provenance remains.
func (s *BrowserCaptureStore) Recover(ctx context.Context) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	_, err := s.control.ExecContext(ctx, `UPDATE browser_capture_sessions SET status='interrupted',progress=progress ||
 jsonb_build_object('status','interrupted','updated_at',now(),'completed_at',now(),'partial',true,'reason','SERVER_RESTARTED',
 'process_exited',false,'profile_removed',false,'finalization_pending',false) ||
 jsonb_build_object('stats',COALESCE(progress->'stats','{}'::jsonb) || '{"in_flight":0}'::jsonb)
 WHERE status IN ('starting','running','stopping','flushing')`)
	return err
}
