package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"ffuuzz/internal/endpoint"
)

// MergeRecordings handles the DB side of an endpoint collapse. For every
// recording whose target_path starts with one of the sourcePrefixes, the path
// is rewritten so that the collapsed segment becomes {_}. When multiple
// recordings end up with the same rewritten path they are physically merged
// (exchanges are moved, duplicates deleted). Campaign and finding references
// preserve their recording identity and content. Implements endpoint.Merger.
func (s *RecordingStore) MergeRecordings(ctx context.Context, origin endpoint.Origin, sourcePrefixes []string, targetPrefix string) (_ int, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if len(sourcePrefixes) == 0 {
		return 0, nil
	}

	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin merge tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx, `SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
		return 0, err
	}

	// Preserve both active inputs and the original traffic used by historical runs.
	type affected struct {
		ID   string `db:"id"`
		Path string `db:"target_path"`
	}

	// Build LIKE conditions for all source prefixes.
	conditions := make([]string, 0, len(sourcePrefixes))
	args := []any{origin.Scheme, origin.Host, origin.Port}
	for _, sp := range sourcePrefixes {
		position := len(args) + 1
		conditions = append(conditions, fmt.Sprintf("(r.target_path = $%d OR r.target_path LIKE $%d ESCAPE '\\')", position, position+1))
		escaped := escapeLikePrefix(sp)
		args = append(args, sp, escaped+"/%")
	}

	query := fmt.Sprintf(`
		SELECT r.id, r.target_path FROM recordings r
		WHERE r.target_scheme = $1 AND r.target_host = $2 AND r.target_port = $3
		  AND (%s)
		  AND r.appendable
		  AND NOT EXISTS (
		      SELECT 1 FROM campaign_recordings cr
		      WHERE cr.recording_id = r.id
		  )
		  AND NOT EXISTS (
		      SELECT 1 FROM findings f WHERE f.seed_recording_id = r.id
		  )
		FOR UPDATE OF r`, strings.Join(conditions, " OR "))

	var affectedRows []affected
	if err := tx.SelectContext(ctx, &affectedRows, query, args...); err != nil {
		return 0, fmt.Errorf("select affected recordings: %w", err)
	}

	if len(affectedRows) == 0 {
		return 0, nil
	}

	// Group recordings that collapse to the same path.
	type pathGroup struct {
		newPath string
		ids     []string
	}
	groups := make(map[string]*pathGroup)
	for _, r := range affectedRows {
		newPath := rewriteTargetPath(r.Path, sourcePrefixes, targetPrefix)
		g, ok := groups[newPath]
		if !ok {
			g = &pathGroup{newPath: newPath}
			groups[newPath] = g
		}
		g.ids = append(g.ids, r.ID)
	}

	merged := 0

	for _, g := range groups {
		// Check if a recording already exists at the new path (e.g. from
		// heuristic normalisation).
		var existing struct {
			ID        string `db:"id"`
			Protected bool   `db:"protected"`
		}
		err := tx.GetContext(ctx, &existing, `
			SELECT r.id, EXISTS(SELECT 1 FROM campaign_recordings cr WHERE cr.recording_id=r.id)
			 OR EXISTS(SELECT 1 FROM findings f WHERE f.seed_recording_id=r.id) AS protected
			FROM recordings r
			WHERE target_scheme = $1 AND target_host = $2 AND target_port = $3 AND target_path = $4
			 AND appendable
			FOR UPDATE OF r`,
			origin.Scheme, origin.Host, origin.Port, g.newPath)

		keeperID := ""
		if err == nil {
			// Appending to a referenced keeper would also alter historical seed traffic.
			if existing.Protected {
				continue
			}
			keeperID = existing.ID
		} else if errors.Is(err, sql.ErrNoRows) {
			// No existing recording. Use the first affected recording as the
			// keeper and update its path.
			keeperID = g.ids[0]
			g.ids = g.ids[1:]

			if _, err = tx.ExecContext(ctx, `
				UPDATE recordings SET target_path = $1 WHERE id = $2`,
				g.newPath, keeperID); err != nil {
				return 0, fmt.Errorf("update keeper path: %w", err)
			}
		} else {
			return 0, fmt.Errorf("check existing recording: %w", err)
		}

		// Move exchanges from non-keeper recordings to the keeper.
		for _, srcID := range g.ids {
			if srcID == keeperID {
				continue
			}

			var maxSeq sql.NullInt64
			if err = tx.GetContext(ctx, &maxSeq, `
				SELECT MAX(seq_order) FROM exchanges WHERE recording_id = $1`, keeperID); err != nil {
				return 0, fmt.Errorf("get max seq: %w", err)
			}
			base := 0
			if maxSeq.Valid {
				base = int(maxSeq.Int64) + 1
			}

			if _, err = tx.ExecContext(ctx, `
				UPDATE exchanges
				SET recording_id = $1,
				    seq_order = seq_order + $2
				WHERE recording_id = $3`,
				keeperID, base, srcID); err != nil {
				return 0, fmt.Errorf("move exchanges: %w", err)
			}

			// Delete the now-empty source recording.
			if _, err = tx.ExecContext(ctx, `DELETE FROM recordings WHERE id = $1`, srcID); err != nil {
				return 0, fmt.Errorf("delete merged recording: %w", err)
			}

			merged++
		}

		// Update keeper's entry_count.
		if _, err = tx.ExecContext(ctx, `
			UPDATE recordings SET entry_count = (
				SELECT COUNT(*) FROM exchanges WHERE recording_id = $1
			) WHERE id = $1`, keeperID); err != nil {
			return 0, fmt.Errorf("update entry count: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit merge: %w", err)
	}

	return merged, nil
}

// rewriteTargetPath replaces the first matching source prefix in path with the
// target prefix. E.g. path="/users/alice/posts", source="/users/alice",
// target="/users/{_}" → "/users/{_}/posts".
func rewriteTargetPath(path string, sourcePrefixes []string, targetPrefix string) string {
	for _, sp := range sourcePrefixes {
		if path == sp || strings.HasPrefix(path, sp+"/") {
			return targetPrefix + path[len(sp):]
		}
	}
	return path
}
