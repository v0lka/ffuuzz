package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"ffuuzz/internal/artifactio"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
)

type ArtifactStore struct {
	db     *sqlx.DB
	logger zerolog.Logger
}

// NewArtifactStore creates an ArtifactStore backed by the given database connection.
func NewArtifactStore(db *sqlx.DB, logger zerolog.Logger) *ArtifactStore {
	return &ArtifactStore{db: db, logger: logger}
}

// GetByFindingID returns the artifact for a given finding.
func (s *ArtifactStore) GetByFindingID(ctx context.Context, findingID string) (_ *model.Artifact, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var a model.Artifact
	err := s.db.GetContext(ctx, &a,
		`SELECT id, finding_id, file_path, created_at, size_bytes, state, error_code, sha256
		 FROM artifacts WHERE finding_id = $1 ORDER BY created_at DESC,id DESC LIMIT 1`, findingID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("get artifact: %w", err)
	}
	return &a, nil
}

// SetPublication never silently succeeds without a durable pending receipt.
func (s *ArtifactStore) SetPublication(ctx context.Context, a model.Artifact) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	id, state, code, size, digest := a.FindingID, a.State, a.ErrorCode, a.SizeBytes, a.SHA256
	// A stale failure cannot erase the digest of an already acknowledged durable file.
	result, err := s.db.ExecContext(ctx, `UPDATE artifacts SET state=$2,error_code=$3,size_bytes=$4,sha256=$5 WHERE finding_id=$1 AND (state<>'READY' OR $2='READY')`, id, state, code, size, digest)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		var ready bool
		if err := s.db.GetContext(ctx, &ready, `SELECT EXISTS(SELECT 1 FROM artifacts WHERE finding_id=$1 AND state='READY')`, id); err != nil {
			return err
		}
		if ready {
			return nil
		}
		return fmt.Errorf("artifact receipt missing")
	}
	return nil
}

// Recover reconciles interrupted publications before any campaign can start.
// Existing finding evidence is never deleted. READY files are verified on read.
func (s *ArtifactStore) Recover(ctx context.Context, dir string) (storageErr error) {
	defer
	// Legacy findings without files get an explicit failure receipt.
	normalizeStorageError(&storageErr)

	if _, err := s.db.ExecContext(ctx, `INSERT INTO artifacts(id,finding_id,file_path,created_at,size_bytes,state,error_code)
 SELECT gen_random_uuid(),f.id,f.campaign_id::text||'/'||f.id::text||'.json',NOW(),0,'FAILED','MISSING_EVIDENCE'
 FROM findings f WHERE NOT EXISTS(SELECT 1 FROM artifacts a WHERE a.finding_id=f.id)`); err != nil {
		return err
	}
	after := "00000000-0000-0000-0000-000000000000"
	for {
		var records []struct {
			model.Artifact
			CampaignID string `db:"campaign_id"`
		}
		if err := s.db.SelectContext(ctx, &records, `SELECT a.*,f.campaign_id FROM artifacts a JOIN findings f ON f.id=a.finding_id WHERE a.state<>'READY' AND a.id>$1 ORDER BY a.id LIMIT 100`, after); err != nil {
			return err
		}
		if len(records) == 0 {
			return nil
		}
		for _, a := range records {
			if err := ctx.Err(); err != nil {
				return err
			}
			after = a.ID
			code := "MISSING_EVIDENCE"
			state := "FAILED"
			size, digest := a.SizeBytes, a.SHA256
			if a.FilePath == filepath.Join(a.CampaignID, a.FindingID+".json") {
				if data, err := artifactio.ReadVerified(ctx, dir, a.FilePath, a.SizeBytes, a.SHA256); err == nil {
					var payload model.ArtifactPayload
					if json.Unmarshal(data, &payload) == nil && payload.FindingID == a.FindingID && payload.CampaignID == a.CampaignID {
						// A crash may follow rename but precede the grouped directory
						// commit. Confirm durability again before promoting PENDING.
						if err := artifactio.SyncRecovered(ctx, dir, a.FilePath); err != nil {
							return fmt.Errorf("sync recovered artifact: %w", err)
						}
						state, code, size, digest = "READY", "", int64(len(data)), artifactio.Digest(data)
					} else {
						code = "INVALID_EVIDENCE"
					}
				} else if !errors.Is(err, os.ErrNotExist) {
					code = "INVALID_EVIDENCE"
				}
			} else {
				code = "INVALID_LOCATION"
			}
			if a.State == state && a.ErrorCode == code && a.SizeBytes == size && a.SHA256 == digest {
				continue
			}
			if err := s.SetPublication(ctx, model.Artifact{FindingID: a.FindingID, State: state, ErrorCode: code, SizeBytes: size, SHA256: digest}); err != nil {
				return err
			}
		}
	}
}
