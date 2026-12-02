package db

import (
	"context"
	"database/sql"
	"fmt"

	"ffuuzz/internal/model"
	"github.com/lib/pq"
)

type corpusStreamRow struct {
	Seed        recordingRow `db:"seed"`
	Order       int64        `db:"source_order"`
	HasExchange bool         `db:"has_exchange"`
	exchangeRow
}

// Constant SQL/parameter shape; ordinality preserves duplicates and caller
// order. Nullable exchanges also retain empty recordings. Only one session is
// accumulated by Go; independent exchanges are emitted one at a time. The
// database may sort/spill a bounded 256-recording batch.
const corpusStreamQuery = `SELECT requested.ord AS source_order,
 r.id AS "seed.id",r.schema_version AS "seed.schema_version",r.created_at AS "seed.created_at",
 r.target_scheme AS "seed.target_scheme",r.target_host AS "seed.target_host",r.target_port AS "seed.target_port",
 r.target_path AS "seed.target_path",r.entry_count AS "seed.entry_count",r.kind AS "seed.kind",r.source AS "seed.source",
 e.id IS NOT NULL AS has_exchange,COALESCE(e.id::text,'') AS id,r.id AS recording_id,
 COALESCE(e.request_id,'') AS request_id,e.started_at,COALESCE(e.duration_ms,0) AS duration_ms,
 COALESCE(e.req_method,'') AS req_method,COALESCE(e.req_path,'') AS req_path,COALESCE(e.req_query,'') AS req_query,
 e.req_headers,e.req_schema_hints,COALESCE(e.req_body_b64,'') AS req_body_b64,
 COALESCE(e.req_body_truncated,false) AS req_body_truncated,COALESCE(e.resp_status,0) AS resp_status,
 e.resp_headers,COALESCE(e.resp_body_b64,'') AS resp_body_b64,COALESCE(e.resp_body_truncated,false) AS resp_body_truncated,
 COALESCE(e.seq_order,0) AS seq_order,COALESCE(e.req_force_query,false) AS req_force_query
 FROM unnest($1::uuid[]) WITH ORDINALITY requested(id,ord)
 JOIN recordings r ON r.id=requested.id LEFT JOIN exchanges e ON e.recording_id=r.id
 ORDER BY requested.ord,e.seq_order,e.id`

// VisitCorpusWithin streams a repeatable-read snapshot, including quota
// preflight. The transaction is closed before campaigning starts: replay never
// pins a database connection or an old MVCC snapshot for the campaign lifetime.
func (s *RecordingStore) VisitCorpusWithin(ctx context.Context, ids []string, limits model.StorageLimits, consume func(model.RecordingSession) error) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	if consume == nil {
		return fmt.Errorf("corpus consumer unavailable")
	}
	tx, err := s.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return fmt.Errorf("begin corpus snapshot: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var bytes, count int64
	if err := tx.QueryRowxContext(ctx, `SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(e))),0),COUNT(*) FROM unnest($1::uuid[]) requested(id) JOIN exchanges e ON e.recording_id=requested.id`, pq.Array(ids)).Scan(&bytes, &count); err != nil {
		return err
	}
	if bytes > limits.CorpusBytes || count > int64(limits.CorpusExchanges) {
		return model.ErrStorageLimit
	}
	const batchSize = 256
	for start := 0; start < len(ids); start += batchSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		rows, err := tx.QueryxContext(ctx, corpusStreamQuery, pq.Array(ids[start:min(start+batchSize, len(ids))]))
		if err != nil {
			return fmt.Errorf("stream corpus: %w", err)
		}
		var current model.RecordingSession
		var order int64
		// Endpoint examples never require materializing their whole capture history.
		flush := func() error {
			if order == 0 || current.Kind == model.RecordingIndependent {
				return nil
			}
			return consume(current)
		}
		read := func() error {
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				if err := ctx.Err(); err != nil {
					return err
				}
				var row corpusStreamRow
				if err := rows.StructScan(&row); err != nil {
					return err
				}
				if row.Order != order {
					if err := flush(); err != nil {
						return err
					}
					current = row.Seed.toModel()
					order = row.Order
				}
				if row.HasExchange {
					if current.Kind == model.RecordingIndependent {
						seed := current
						seed.EntryCount = 1
						seed.Entries = []model.Exchange{row.toModel(0, s.logger)}
						if err := consume(seed); err != nil {
							return err
						}
					} else {
						current.Entries = append(current.Entries, row.toModel(0, s.logger))
					}
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if err := rows.Close(); err != nil {
				return err
			}
			return flush()
		}
		if err := read(); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit corpus snapshot: %w", err)
	}
	return nil
}
