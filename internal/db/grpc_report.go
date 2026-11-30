package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ffuuzz/internal/model"
)

// Fixed projections exclude private data and bound text inside PostgreSQL.
const grpcReportCampaignQuery = `SELECT statement_timestamp(), jsonb_build_object(
 'id',id,'schema_id',left(data->>'schema_id',64),'method',left(data->>'method',512),
 'status',left(status,32),'created_at',created_at,'updated_at',COALESCE((data->>'updated_at')::timestamptz,created_at),
 'tests',COALESCE((data->>'tests')::int,0),'calls_issued',COALESCE((data->>'calls_issued')::int,0),
 'max_rpcs',COALESCE((data->>'max_rpcs')::int,0),'findings',COALESCE((data->>'findings')::int,0),
 'stats',` + grpcReportCampaignStats + `,
 'started_at',(data->>'started_at')::timestamptz,'finished_at',(data->>'finished_at')::timestamptz,
 'completion_reason',COALESCE(left(data->>'completion_reason',32),''),'run',` + grpcReportRunManifest + `)
 FROM grpc_objects WHERE kind='campaign' AND id=$1`

// Project a fixed, bounded manifest instead of copying arbitrary JSON extensions.
const grpcReportRunManifest = `CASE WHEN jsonb_typeof(data->'run')='object' THEN jsonb_build_object(
 'id',left(data#>>'{run,id}',36),'build',` + grpcReportBuild + `,'config_version',(data#>>'{run,config_version}')::int,
 'algorithm_version',left(data#>>'{run,algorithm_version}',64),'seed',((data#>>'{run,seed}')::bigint)::text,
 'schema_digest',left(data#>>'{run,schema_digest}',64),'recording_id',COALESCE(left(data#>>'{run,recording_id}',36),''),
 'operators',CASE WHEN jsonb_typeof(data#>'{run,operators}')='array' THEN
 (SELECT COALESCE(jsonb_agg(operator),'[]'::jsonb) FROM
 (SELECT left(value,64) AS operator FROM jsonb_array_elements_text(data#>'{run,operators}') LIMIT 7) bounded) ELSE '[]'::jsonb END,
 'max_tests',(data#>>'{run,max_tests}')::int,'max_rpcs',(data#>>'{run,max_rpcs}')::int,
 'duration_sec',(data#>>'{run,duration_sec}')::int,'rps',(data#>>'{run,rps}')::int,'confirm_runs',(data#>>'{run,confirm_runs}')::int,
 'stream',(data#>>'{run,stream}')::boolean,'request_messages',(data#>>'{run,request_messages}')::int,'request_bytes',(data#>>'{run,request_bytes}')::int) ELSE 'null'::jsonb END`

// Known build fields retain exact values; private extensions never enter reports.
const grpcReportBuild = `CASE WHEN jsonb_typeof(data#>'{run,build}')='object'
 AND octet_length(data#>>'{run,build,release}')<=64 AND octet_length(data#>>'{run,build,go_version}')<=64
 AND COALESCE(octet_length(data#>>'{run,build,revision}'),0)<=64
 AND COALESCE(octet_length(data#>>'{run,build,source_sha256}'),0)<=64 THEN jsonb_build_object(
 'release',data#>>'{run,build,release}','go_version',data#>>'{run,build,go_version}',
 'revision',COALESCE(data#>>'{run,build,revision}',''),'source_sha256',COALESCE(data#>>'{run,build,source_sha256}',''),
 'dirty',CASE WHEN jsonb_typeof(data#>'{run,build,dirty}')='boolean' THEN data#>'{run,build,dirty}' ELSE 'null'::jsonb END) ELSE 'null'::jsonb END`

// Only known numeric counters cross the boundary; arbitrary JSON keys stay private.
const grpcReportCampaignStats = `jsonb_build_object(
 'attempts',COALESCE((data#>>'{stats,attempts}')::int,0),
 'headers_sent',COALESCE((data#>>'{stats,headers_sent}')::int,0),
 'messages_sent',COALESCE((data#>>'{stats,messages_sent}')::int,0),
 'headers_received',COALESCE((data#>>'{stats,headers_received}')::int,0),
 'messages_received',COALESCE((data#>>'{stats,messages_received}')::int,0),
 'retries_rejected',COALESCE((data#>>'{stats,retries_rejected}')::int,0))`

const grpcReportFindingsQuery = `SELECT jsonb_build_object(
 'id',id,'campaign_id',parent_id,'schema_id',left(data->>'schema_id',64),
 'method',left(data->>'method',512),'created_at',created_at,
 'criterion',jsonb_build_object('kind',left(data#>>'{criterion,kind}',64),'status_code',COALESCE((data#>>'{criterion,status_code}')::int,0)),
 'operator',left(data->>'operator',64),'field',left(data->>'field',256),
 'confirmed',COALESCE((data->>'confirmed')::boolean,false),
 'confirmation_runs',COALESCE((data->>'runs')::int,0),'confirmation_matched',COALESCE((data->>'matched')::int,0),
 'reproduced',CASE WHEN data->'reproduced' IN ('true'::jsonb,'false'::jsonb) THEN data->'reproduced' ELSE 'null'::jsonb END,
 'reproduction_calls',COALESCE((data->>'reproduction_calls')::int,0),
 'reproduction_stats',jsonb_build_object(
 'attempts',COALESCE((data#>>'{reproduction_stats,attempts}')::int,0),
 'headers_sent',COALESCE((data#>>'{reproduction_stats,headers_sent}')::int,0),
 'messages_sent',COALESCE((data#>>'{reproduction_stats,messages_sent}')::int,0),
 'headers_received',COALESCE((data#>>'{reproduction_stats,headers_received}')::int,0),
 'messages_received',COALESCE((data#>>'{reproduction_stats,messages_received}')::int,0),
 'retries_rejected',COALESCE((data#>>'{reproduction_stats,retries_rejected}')::int,0)),
 'evidence_stored',COALESCE(jsonb_typeof(data->'evidence')='object',false),
 'evidence_truncated',COALESCE((data->>'evidence_truncated')::boolean,false),
 'metadata_truncated',COALESCE(length(data->>'method')>512 OR length(data->>'field')>256
 OR length(data->>'operator')>64 OR length(data#>>'{criterion,kind}')>64 OR length(data->>'schema_id')>64,false))
 FROM grpc_objects WHERE kind='finding' AND parent_id=$1 ORDER BY created_at,id LIMIT $2`

// A read-only transaction observes committed state without locking running campaigns.
func (s *GRPCHistoryStore) GRPCCampaignReportSnapshot(ctx context.Context, id string) (_ *model.GRPCCampaignReportSnapshot, storageErr error) {
	defer normalizeStorageError(&storageErr)
	tx, err := s.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // Commit closes a successful transaction.
	out := &model.GRPCCampaignReportSnapshot{Findings: []model.GRPCReportFinding{}}
	var campaign json.RawMessage
	if err := tx.QueryRowxContext(ctx, grpcReportCampaignQuery, id).Scan(&out.AsOf, &campaign); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(campaign, &out.Campaign); err != nil {
		return nil, err
	}
	rows, err := tx.QueryxContext(ctx, grpcReportFindingsQuery, id, model.MaxReportFindings+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Rows.Err and explicit Close handle read errors.
	bytesRead := len(campaign)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(out.Findings) == model.MaxReportFindings {
			return nil, model.ErrReportLimit
		}
		var data json.RawMessage
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		bytesRead += len(data)
		if bytesRead > model.MaxReportSnapshotBytes {
			return nil, model.ErrReportLimit
		}
		var finding model.GRPCReportFinding
		if err := json.Unmarshal(data, &finding); err != nil {
			return nil, err
		}
		out.Findings = append(out.Findings, finding)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}
