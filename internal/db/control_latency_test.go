package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

// Measure the real journal against concurrent proxy writes and a retained 8 MiB corpus.
func BenchmarkControlReceiptLatency(b *testing.B) {
	for _, version := range []uint{35, 36} {
		b.Run(fmt.Sprintf("schema=%d", version), func(b *testing.B) {
			benchmarkReceiptLatency(b, "stop_campaign", version)
		})
	}
}

// Current cancellation updates its reserved latch and polls it on the runtime control pool.
// This measures persistence latency, not cancellation of target traffic or run finalization.
func BenchmarkRunCancellationLatency(b *testing.B) {
	benchmarkReceiptLatency(b, "stop_campaign", 0)
}

// Ordinary starts deliberately keep the data quota; report their latency independently.
func BenchmarkStartReceiptLatency(b *testing.B) {
	benchmarkReceiptLatency(b, "start_campaign", 36)
}

func benchmarkReceiptLatency(b *testing.B, kind string, version uint) {
	for _, load := range []string{"idle", "proxy", "snapshot", "import", "mixed", "combined"} {
		b.Run(load, func(b *testing.B) {
			// Compare real historical schemas without downgrading the shared acceptance database.
			dsn := migrationFixture(b, version)
			var d *Database
			var err error
			if version == 0 {
				// Migrate an isolated schema and use the same reserved pools as a real runtime.
				pool := config.DefaultPoolConfig()
				pool.MaxOpenConns, pool.MaxIdleConns = 16, 16
				d, err = OpenRuntime(dsn, zerolog.Nop(), pool)
			} else {
				var pool *sqlx.DB
				pool, err = sqlx.Connect("postgres", dsn)
				d = &Database{DB: pool}
				if err == nil {
					d.DB.SetMaxOpenConns(16)
					d.DB.SetMaxIdleConns(16)
				}
			}
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = d.Close() })
			ctx, cancel := context.WithCancel(context.Background())
			var workers sync.WaitGroup
			stopLoads := make(chan struct{})
			var stopOnce sync.Once
			stopWorkers := func() {
				// Drain each finite COPY before cancelling its transaction context.
				stopOnce.Do(func() { close(stopLoads) })
				workers.Wait()
				cancel()
			}
			failures := make(chan error, 1)
			var traffic, archives, imports atomic.Int64
			store := NewCampaignStore(d.DB, zerolog.Nop())
			key := uuid.NewString()
			campaign := model.Campaign{ID: uuid.NewString(), Name: "control latency fixture", Status: model.CampaignCreated, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), Config: model.CampaignConfig{Reproducibility: model.RunInputRetention{RetainInputs: true}}}
			if err := store.Create(ctx, campaign); err != nil {
				b.Fatal(err)
			}
			run := model.CampaignRun{ID: uuid.NewString(), CampaignID: campaign.ID, CreatedAt: time.Now().UTC(), Seed: 17, ConfigVersion: model.CampaignRunConfigVersion, AlgorithmVersion: model.CampaignRunAlgorithmVersion, Config: campaign.Config, RecordingIDs: []string{}}
			if version == 0 {
				err = store.BeginRun(ctx, &campaign, run)
			} else {
				err = beginHistoricalBenchmarkRun(ctx, d.DB, run)
			}
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				stopWorkers()
				_, _ = d.DB.Exec(`DELETE FROM operation_requests WHERE key_hash LIKE $1`, key+"%")
				_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, campaign.ID)
				_, _ = d.DB.Exec(`DELETE FROM recordings WHERE target_host=$1`, key+".latency.invalid")
			})
			// Workload bytes are synthetic; the same bounded corpus is reused between publications.
			source := corpus.MemorySource{Sessions: make([]model.RecordingSession, 128)}
			for i := range source.Sessions {
				source.Sessions[i] = model.RecordingSession{ID: uuid.NewString(), Kind: model.RecordingIndependent, SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: "fixture.invalid", Port: 80, Path: fmt.Sprint("/", i)}, Entries: []model.Exchange{{RequestID: uuid.NewString(), Request: model.RequestData{Method: "POST", Path: "/fixture", BodyB64: strings.Repeat("c3ludGhldGlj", 5500)}, Response: model.ResponseData{Status: 200}}}}
			}
			digest := source.Digest()
			launch := func(work func() error) {
				workers.Add(1)
				go func() {
					defer workers.Done()
					for {
						select {
						case <-stopLoads:
							return
						default:
						}
						if err := work(); err != nil {
							if ctx.Err() == nil {
								// Retain the first failure without blocking worker shutdown.
								select {
								case failures <- err:
								default:
								}
							}
							return
						}
					}
				}()
			}
			if load == "proxy" || load == "mixed" || load == "combined" {
				for range 4 {
					launch(func() error {
						session := model.RecordingSession{SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: key + ".latency.invalid", Port: 80, Path: "/captured"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), Request: model.RequestData{Method: "POST", Path: "/captured", BodyB64: "c3ludGhldGlj"}, Response: model.ResponseData{Status: 200}}}}
						var err error
						if version == 0 {
							_, _, err = NewRecordingStore(d.DB, zerolog.Nop()).FindOrAppend(ctx, session)
						} else {
							err = writeHistoricalBenchmarkRecording(ctx, d.DB, session, true)
						}
						if err == nil {
							traffic.Add(1)
						}
						return err
					})
				}
			}
			if load == "snapshot" || load == "mixed" || load == "combined" {
				launch(func() error {
					err := store.SaveRunInputs(ctx, run.ID, digest, nil, func(consume func(model.RecordingSession) error) error {
						for _, session := range source.Sessions {
							if err := consume(session); err != nil {
								return err
							}
						}
						return nil
					})
					if err != nil {
						return err
					}
					archives.Add(1)
					return store.DeleteRunInputs(ctx, campaign.ID, run.ID)
				})
			}
			// Repeated large imports exercise admission while their rows are prepared and committed.
			if load == "import" || load == "combined" {
				entries := make([]model.Exchange, len(source.Sessions))
				for i, session := range source.Sessions {
					entries[i] = session.Entries[0]
				}
				launch(func() error {
					session := model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: key + ".latency.invalid", Port: 80, Path: "/imported"}, Entries: entries}
					var err error
					if version == 0 {
						_, err = NewRecordingStore(d.DB, zerolog.Nop()).Upsert(ctx, session)
					} else {
						err = writeHistoricalBenchmarkRecording(ctx, d.DB, session, false)
					}
					if err != nil {
						return err
					}
					imports.Add(1)
					_, err = d.DB.ExecContext(ctx, `DELETE FROM recordings WHERE id=$1`, session.ID)
					return err
				})
			}
			ledger := d.NewOperationStore()
			controls := d.NewRunControlStore()
			accepted, completed := make([]time.Duration, b.N), make([]time.Duration, b.N)
			// Go calibrates benchmarks with one probe first; warm up all writers before measuring.
			if load == "combined" {
				deadline := time.NewTimer(10 * time.Second)
				defer deadline.Stop()
				for traffic.Load() == 0 || archives.Load() == 0 || imports.Load() == 0 {
					select {
					case err := <-failures:
						b.Fatal("combined load startup failed", err)
					case <-deadline.C:
						b.Fatal("combined writers did not start")
					case <-time.After(10 * time.Millisecond):
					}
				}
			}
			b.ResetTimer()
			for i := range b.N {
				command, finish := context.WithTimeout(ctx, 10*time.Second)
				o := operations.Operation{ID: uuid.NewString(), Kind: kind, KeyHash: fmt.Sprintf("%s_%d", key, i), Fingerprint: "fixture", ResourceID: campaign.ID, Status: "QUEUED", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
				if version == 0 {
					// Each probe has a fresh accepted-start reservation; Start admission is untimed.
					b.StopTimer()
					o.Kind, o.RunID = "start_campaign", o.ID
					_, created, err := ledger.Claim(command, o)
					if err != nil || !created {
						finish()
						b.Fatal("start reservation rejected", created, err)
					}
					b.StartTimer()
				}
				started := time.Now()
				if version == 0 {
					// Only the durable latch and its observation count toward Stop latency.
					var control *model.RunControl
					control, err = controls.Request(command, "http", campaign.ID, o.RunID)
					accepted[i] = time.Since(started)
					if err == nil && (control == nil || !control.Requested || control.Closed) {
						err = fmt.Errorf("cancellation reservation was not updated")
					}
					if err == nil {
						control, err = controls.Get(command, control.ID)
						if err == nil && (control == nil || !control.Requested) {
							err = fmt.Errorf("cancellation reservation was not observable")
						}
					}
				} else {
					var created bool
					_, created, err = ledger.Claim(command, o)
					accepted[i] = time.Since(started)
					if err == nil && !created {
						err = fmt.Errorf("control receipt already exists")
					}
					if err == nil {
						o.Status = "COMPLETED"
						o.UpdatedAt = time.Now().UTC()
						err = ledger.Update(command, o)
					}
				}
				completed[i] = time.Since(started)
				finish()
				if err != nil {
					b.Fatal("control command rejected", err)
				}
				// A fixed probe interval samples both snapshot publication and cleanup phases.
				b.StopTimer()
				if version == 0 {
					// Removing an unstarted receipt also releases its reserved latch via real triggers.
					if _, err := d.DB.ExecContext(ctx, `DELETE FROM operation_requests WHERE id=$1`, o.ID); err != nil {
						b.Fatal(err)
					}
				}
				time.Sleep(20 * time.Millisecond)
				b.StartTimer()
			}
			b.StopTimer()
			stopWorkers()
			select {
			case err := <-failures:
				b.Fatal("background load failed", err)
			default:
			}
			// Every configured workload must have made progress during the probe window.
			if load == "combined" && (traffic.Load() == 0 || archives.Load() == 0 || imports.Load() == 0) {
				b.Fatal("combined workload did not exercise all writers")
			}
			labels := map[string][]time.Duration{"accept": accepted, "settle": completed}
			if version == 0 {
				labels = map[string][]time.Duration{"request": accepted, "observe": completed}
			}
			for label, samples := range labels {
				slices.Sort(samples)
				if len(samples) != 0 {
					b.ReportMetric(float64(samples[(len(samples)-1)*95/100])/float64(time.Millisecond), label+"-p95-ms")
					b.ReportMetric(float64(samples[len(samples)-1])/float64(time.Millisecond), label+"-max-ms")
				}
			}
			b.ReportMetric(float64(traffic.Load()), "captured")
			b.ReportMetric(float64(archives.Load()), "snapshots")
			b.ReportMetric(float64(imports.Load()), "imports")
		})
	}
}

// Historical schemas cannot use today's BeginRun columns (for example build_info).
// Keep historical compatibility in test fixtures rather than the production run writer.
func beginHistoricalBenchmarkRun(ctx context.Context, db *sqlx.DB, run model.CampaignRun) error {
	cfg, err := json.Marshal(run.Config)
	if err != nil {
		return err
	}
	tx, err := db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO campaign_runs(id,campaign_id,status,created_at,seed,config_version,algorithm_version,config,recording_ids)
 VALUES($1,$2,'STARTING',$3,$4,$5,$6,$7,'[]'::jsonb)`, run.ID, run.CampaignID, run.CreatedAt, run.Seed, run.ConfigVersion, run.AlgorithmVersion, cfg); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE campaigns SET status='STARTING',active_run_id=$1,started_at=$2,updated_at=$2 WHERE id=$3`, run.ID, run.CreatedAt, run.CampaignID); err != nil {
		return err
	}
	return tx.Commit()
}

// Freeze the historical recording workload before req_force_query was introduced.
// Real FK, owner and statement-quota triggers still cover every retained row.
func writeHistoricalBenchmarkRecording(ctx context.Context, db *sqlx.DB, session model.RecordingSession, appendCapture bool) error {
	tx, err := db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
		return err
	}
	id, count := session.ID, 0
	if appendCapture {
		err = tx.QueryRowxContext(ctx, `SELECT id,entry_count FROM recordings WHERE target_scheme=$1 AND target_host=$2 AND target_port=$3 AND target_path=$4 AND appendable FOR UPDATE`, session.Target.Scheme, session.Target.Host, session.Target.Port, session.Target.Path).Scan(&id, &count)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if id == "" {
		id = uuid.NewString()
	}
	if count == 0 {
		source := "json"
		if appendCapture {
			source = "proxy"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count,kind,source,appendable)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,'independent',$9,$10)`, id, session.SchemaVersion, session.CreatedAt, session.Target.Scheme, session.Target.Host, session.Target.Port, session.Target.Path, len(session.Entries), source, appendCapture); err != nil {
			return err
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE recordings SET entry_count=entry_count+$1,created_at=GREATEST(created_at,$2) WHERE id=$3`, len(session.Entries), session.CreatedAt, id); err != nil {
		return err
	}
	// Live captures use INSERT; bulk imports retain one bounded COPY stream.
	const columns = `recording_id,request_id,started_at,duration_ms,req_method,req_path,req_query,req_headers,req_schema_hints,req_body_b64,req_body_truncated,resp_status,resp_headers,resp_body_b64,resp_body_truncated,seq_order`
	batch := len(session.Entries) >= 16
	query := `INSERT INTO exchanges (` + columns + `) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`
	if batch {
		query = `COPY exchanges (` + columns + `) FROM STDIN`
	}
	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for i, exchange := range session.Entries {
		request, err := json.Marshal(exchange.Request.Headers)
		if err != nil {
			return err
		}
		hints, err := json.Marshal(exchange.Request.SchemaHints)
		if err != nil {
			return err
		}
		response, err := json.Marshal(exchange.Response.Headers)
		if err != nil {
			return err
		}
		if _, err := stmt.ExecContext(ctx, id, exchange.RequestID, exchange.StartedAt, exchange.DurationMs, exchange.Request.Method, exchange.Request.Path, exchange.Request.Query, string(request), string(hints), exchange.Request.BodyB64, exchange.Request.BodyTruncated, exchange.Response.Status, string(response), exchange.Response.BodyB64, exchange.Response.BodyTruncated, count+i); err != nil {
			return err
		}
	}
	if batch {
		if _, err := stmt.ExecContext(ctx); err != nil {
			return err
		}
	}
	if err := stmt.Close(); err != nil {
		return err
	}
	return tx.Commit()
}
