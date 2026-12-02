package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/buildinfo"
	"ffuuzz/internal/config"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/jobruntime"
	"ffuuzz/internal/store"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

type restoreFixtureFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type restoreFixtureManifest struct {
	Format           int                  `json:"format"`
	Application      *model.BuildInfo     `json:"application"`
	ExecutableSHA256 string               `json:"executable_sha256"`
	PostgreSQL       string               `json:"postgresql"`
	SchemaVersion    int                  `json:"schema_version"`
	Files            []restoreFixtureFile `json:"files"`
}

// Reject DSN overrides before creating or dropping any disposable database.
func restoreFixtureURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") ||
		u.Hostname() != "127.0.0.1" || u.Path != "/ffuuzz_fixes_acceptance" ||
		u.User == nil || u.User.Username() == "" || u.Fragment != "" {
		return nil, errors.New("dedicated local acceptance database required")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, errors.New("invalid acceptance port")
		}
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, errors.New("invalid acceptance options")
	}
	for key, values := range q {
		if len(values) != 1 || key != "sslmode" || values[0] != "disable" {
			return nil, errors.New("acceptance DSN overrides are forbidden")
		}
	}
	q.Set("sslmode", "disable")
	q.Set("connect_timeout", "5")
	u.RawQuery = q.Encode()
	// Trust-auth fixtures must not consult the operator's personal .pgpass.
	if _, present := u.User.Password(); !present {
		u.User = url.UserPassword(u.User.Username(), "synthetic-unused-password")
	}
	return u, nil
}

func TestBackupRestoreAcceptanceDSNGuard(t *testing.T) {
	for _, raw := range []string{
		"postgres://fixture@127.0.0.1:55442/ffuuzz_fixes_acceptance?sslmode=disable",
		"postgresql://fixture@127.0.0.1/ffuuzz_fixes_acceptance",
	} {
		if _, err := restoreFixtureURL(raw); err != nil {
			t.Fatal("valid disposable DSN rejected")
		}
	}
	for _, raw := range []string{
		"postgres://fixture@localhost/ffuuzz_fixes_acceptance",
		"postgres://fixture@127.0.0.1/ffuuzz",
		"postgres://fixture@127.0.0.1/ffuuzz_fixes_acceptance?host=external.invalid",
		"postgres://fixture@127.0.0.1/ffuuzz_fixes_acceptance?options=-csearch_path=public",
		"postgres://fixture@127.0.0.1/ffuuzz_fixes_acceptance?sslmode=disable&sslmode=require",
	} {
		if _, err := restoreFixtureURL(raw); err == nil {
			t.Fatal("unsafe acceptance DSN accepted")
		}
	}
}

var restoreDatabaseName = regexp.MustCompile(`^ffuuzz_restore_[a-f0-9]{24}_(src|dst)$`)

// Only generated database names reach CREATE/DROP; the supplied parent is untouched.
func restoreFixtureDatabase(t *testing.T, ctx context.Context, admin *sqlx.DB, parent *url.URL, suffix string) (*url.URL, string) {
	t.Helper()
	name := "ffuuzz_restore_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:24] + "_" + suffix
	if !restoreDatabaseName.MatchString(name) {
		t.Fatal("invalid generated database identity")
	}
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+pq.QuoteIdentifier(name)+" TEMPLATE template0"); err != nil {
		t.Fatal("creating isolated restore database requires CREATEDB privilege", err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanup, "DROP DATABASE IF EXISTS "+pq.QuoteIdentifier(name)); err != nil {
			t.Error("cleaning isolated restore database failed", err)
		}
	})
	out := *parent
	out.Path, out.RawPath = "/"+name, ""
	return &out, name
}

// This is the existing maintenance owner lock, held across dump and file copy.
func restoreOfflineGuard(ctx context.Context, database *sqlx.DB) (*sqlx.Tx, error) {
	tx, err := database.BeginTxx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err = lockHistoryMaintenance(ctx, tx); err == nil {
		var pending int
		err = tx.GetContext(ctx, &pending, "SELECT count(*) FROM history_artifact_deletions")
		if err == nil && pending != 0 {
			err = ErrCleanupPending
		}
	}
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func restoreFixtureDigest(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return n, hex.EncodeToString(h.Sum(nil)), err
}

// Copy only the known synthetic fixture files, never an operator-selected tree.
func restoreFixtureCopy(t *testing.T, from, to, relative string) {
	t.Helper()
	if !filepath.IsLocal(relative) {
		t.Fatal("invalid fixture-relative path")
	}
	data, err := os.ReadFile(filepath.Join(from, relative))
	if err != nil {
		t.Fatal("reading synthetic fixture file failed")
	}
	path := filepath.Join(to, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatal("copying synthetic fixture file failed")
	}
}

func restoreFixtureVerify(root string, manifest restoreFixtureManifest) error {
	if manifest.Format != 1 || manifest.Application == nil || len(manifest.ExecutableSHA256) != 64 || manifest.SchemaVersion < 1 {
		return errors.New("incomplete restore manifest")
	}
	for _, file := range manifest.Files {
		if !filepath.IsLocal(file.Path) {
			return errors.New("invalid manifest path")
		}
		path := filepath.Join(root, file.Path)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			return errors.New("missing or non-private bundle file")
		}
		size, digest, err := restoreFixtureDigest(path)
		if err != nil || size != file.Bytes || digest != file.SHA256 {
			return errors.New("restore bundle integrity check failed")
		}
	}
	return nil
}

// Connection parameters stay out of process arguments and command diagnostics.
func restoreFixturePG(t *testing.T, ctx context.Context, tool string, database *url.URL, privateRoot string, args ...string) {
	t.Helper()
	if !restoreDatabaseName.MatchString(strings.TrimPrefix(database.Path, "/")) {
		t.Fatal("PostgreSQL tool destination is not an isolated fixture")
	}
	command := exec.CommandContext(ctx, tool, args...)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "PG") {
			command.Env = append(command.Env, entry)
		}
	}
	password, _ := database.User.Password()
	port := database.Port()
	if port == "" {
		port = "5432"
	}
	command.Env = append(command.Env, "PGHOST=127.0.0.1", "PGPORT="+port,
		"PGDATABASE="+strings.TrimPrefix(database.Path, "/"), "PGUSER="+database.User.Username(),
		"PGPASSWORD="+password, "PGSSLMODE=disable", "PGCONNECT_TIMEOUT=5",
		"PGPASSFILE="+filepath.Join(privateRoot, "unused-pgpass"), "PGAPPNAME=ffuuzz_restore_acceptance")
	var diagnostic bytes.Buffer
	command.Stdout, command.Stderr = &diagnostic, &diagnostic
	if err := command.Run(); err != nil {
		t.Fatalf("%s failed; command output withheld to protect backup contents", filepath.Base(tool))
	}
}

// Exercise actual dump/restore in fresh databases without starting any producer.
func TestLiveBackupRestoreSynthetic(t *testing.T) {
	rawDSN := os.Getenv("FFUUZZ_FIX_TEST_DSN")
	if rawDSN == "" {
		if os.Getenv("FFUUZZ_REQUIRE_DB_TESTS") == "1" {
			t.Fatal("FFUUZZ_FIX_TEST_DSN is required")
		}
		t.Skip("disposable local PostgreSQL and pg_dump/pg_restore required")
	}
	parent, err := restoreFixtureURL(rawDSN)
	if err != nil {
		t.Fatal(err)
	}
	dumpTool, err := exec.LookPath("pg_dump")
	if err != nil {
		t.Fatal("pg_dump is required for opted-in restore acceptance")
	}
	restoreTool, err := exec.LookPath("pg_restore")
	if err != nil {
		t.Fatal("pg_restore is required for opted-in restore acceptance")
	}
	// No real environment credentials or project .env participate in this fixture.
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "PG") || strings.HasPrefix(key, "FFUUZZ_") {
			t.Setenv(key, "")
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, key := range []string{"FFUUZZ_API_TOKEN", "FFUUZZ_RPS", "FFUUZZ_MAX_BODY_BYTES", "FFUUZZ_DB_STORAGE_ROWS"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	admin, err := sqlx.ConnectContext(ctx, "postgres", parent.String())
	if err != nil {
		t.Fatal("disposable acceptance PostgreSQL is unavailable")
	}
	t.Cleanup(func() { _ = admin.Close() })
	sourceURL, sourceName := restoreFixtureDatabase(t, ctx, admin, parent, "src")
	destinationURL, _ := restoreFixtureDatabase(t, ctx, admin, parent, "dst")
	source, err := OpenRuntimeContext(ctx, sourceURL.String(), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = source.Close() })
	if tx, err := restoreOfflineGuard(ctx, source.DB); !errors.Is(err, ErrRuntimeOwned) {
		if tx != nil {
			_ = tx.Rollback()
		}
		t.Fatal("offline backup accepted a running database owner", err)
	}

	// Seed one linked research history and its durable acceptance receipt.
	root := t.TempDir()
	sourceRoot, bundleRoot, destinationRoot := filepath.Join(root, "source"), filepath.Join(root, "bundle"), filepath.Join(root, "restored")
	artifactsRoot := filepath.Join(sourceRoot, "artifacts")
	for _, path := range []string{artifactsRoot, bundleRoot, destinationRoot} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	recordingID, campaignID, findingID, runID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	recording := model.RecordingSession{ID: recordingID, SchemaVersion: 1, CreatedAt: now, Source: "proxy", Kind: model.RecordingScenario,
		Target:  model.TargetInfo{Scheme: "http", Host: "restore.invalid", Port: 80, Path: "/synthetic"},
		Entries: []model.Exchange{{RequestID: "synthetic-request", StartedAt: now, Request: model.RequestData{Method: "GET", Path: "/synthetic"}, Response: model.ResponseData{Status: 200}}}}
	if _, err := NewRecordingStore(source.DB, zerolog.Nop()).Upsert(ctx, recording); err != nil {
		t.Fatal(err)
	}
	campaigns := NewCampaignStore(source.DB, zerolog.Nop())
	campaign := model.Campaign{ID: campaignID, Name: "synthetic restore", Status: model.CampaignCreated, CreatedAt: now, UpdatedAt: now, RecordingIDs: []string{recordingID}}
	if err := campaigns.Create(ctx, campaign); err != nil {
		t.Fatal(err)
	}
	run := model.CampaignRun{ID: runID, CampaignID: campaignID, CreatedAt: now, Seed: 17, ConfigVersion: model.CampaignRunConfigVersion, AlgorithmVersion: model.CampaignRunAlgorithmVersion, RecordingIDs: campaign.RecordingIDs, Config: campaign.Config}
	if err := campaigns.BeginRun(ctx, &campaign, run); err != nil {
		t.Fatal(err)
	}
	if ok, err := campaigns.UpdateStatus(ctx, campaignID, model.CampaignStarting, model.CampaignRunning); err != nil || !ok {
		t.Fatal("starting synthetic run failed", err)
	}
	relativeArtifact := filepath.Join("artifacts", campaignID, findingID+".json")
	artifactPath := filepath.Join(campaignID, findingID+".json")
	payload, err := json.Marshal(model.ArtifactPayload{SchemaVersion: 2, FindingID: findingID, CampaignID: campaignID, RunID: runID, Session: recording})
	if err != nil {
		t.Fatal(err)
	}
	artifact := model.Artifact{ID: uuid.NewString(), FindingID: findingID, FilePath: artifactPath, CreatedAt: now, State: "PENDING"}
	finding := model.Finding{ID: findingID, CampaignID: campaignID, Type: model.FindingServerError, Status: model.FindingConfirmed, Signature: "synthetic-restore", Method: "GET", Endpoint: "http://restore.invalid/synthetic", SeedRecordingID: recordingID, CreatedAt: now}
	if err := source.NewFindingStore(zerolog.Nop()).CreateWithArtifact(ctx, finding, artifact); err != nil {
		t.Fatal(err)
	}
	if err := artifactio.Write(ctx, artifactsRoot, artifactPath, payload); err != nil {
		t.Fatal(err)
	}
	artifact.State, artifact.SizeBytes, artifact.SHA256 = "READY", int64(len(payload)), artifactio.Digest(payload)
	if err := NewArtifactStore(source.DB, zerolog.Nop()).SetPublication(ctx, artifact); err != nil {
		t.Fatal(err)
	}
	if err := campaigns.IncrementTests(ctx, campaignID, 3); err != nil {
		t.Fatal(err)
	}
	if err := campaigns.CompleteRun(ctx, runID, model.CampaignFinished, model.ExecutionStats{TasksCompleted: 3}, "COMPLETED"); err != nil {
		t.Fatal(err)
	}
	receipt := jobruntime.Operation{ID: uuid.NewString(), Kind: "create_campaign", KeyHash: strings.Repeat("a", 64), Fingerprint: strings.Repeat("b", 64), Status: "QUEUED", ResourceID: campaignID, CreatedAt: now, UpdatedAt: now}
	ledger := source.NewOperationStore()
	if _, fresh, err := ledger.Claim(ctx, receipt); err != nil || !fresh {
		t.Fatal("accepting synthetic receipt failed", err)
	}
	receipt.Status, receipt.Result = "COMPLETED", json.RawMessage(`{"synthetic":true}`)
	if err := ledger.Update(ctx, receipt); err != nil {
		t.Fatal(err)
	}
	acknowledged, err := ledger.Get(ctx, receipt.ID)
	if err != nil || acknowledged == nil {
		t.Fatal("reading acknowledged synthetic receipt failed", err)
	}
	receipt = *acknowledged
	// The current full-schema restore must preserve history frozen by migration 049.
	history := publishedHistory(t, source)
	limits := model.DefaultStorageLimits()
	limits.DatabaseRows = 123456
	if err := source.ConfigureStorage(ctx, limits); err != nil {
		t.Fatal(err)
	}
	assertBatchQuota(t, source)

	// Private configuration includes both saved values and launch-time overrides.
	const syntheticSecret = "SYNTHETIC_RESTORE_ONLY_TOKEN_12345678"
	env := "FFUUZZ_API_TOKEN='" + syntheticSecret + "'\nFFUUZZ_RPS=7\nFFUUZZ_MAX_BODY_BYTES=1024\nFFUUZZ_DB_STORAGE_ROWS=123456\n"
	if err := os.WriteFile(filepath.Join(sourceRoot, ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	launch := []byte("{\"rps_environment\":11,\"max_body_flag\":4096}\n")
	if err := os.WriteFile(filepath.Join(sourceRoot, "launch.json"), launch, 0o600); err != nil {
		t.Fatal(err)
	}
	ca, err := store.NewCertStore(config.CertCacheConfig{CertDir: filepath.Join(sourceRoot, "certs")}, config.TLSConfig{}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	originalCA := ca.RootCAPEM()
	deletedCampaign, deletedFinding := uuid.NewString(), uuid.NewString()
	deletedPath := filepath.Join(deletedCampaign, deletedFinding+".json")
	if err := artifactio.Write(ctx, artifactsRoot, deletedPath, []byte("synthetic deleted evidence")); err != nil {
		t.Fatal(err)
	}
	canonicalRoot, err := artifactio.DeletionRoot(artifactsRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.DB.ExecContext(ctx, "INSERT INTO history_artifact_deletions(finding_id,campaign_id,artifact_root) VALUES($1,$2,$3)", deletedFinding, deletedCampaign, canonicalRoot); err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	offline, err := sqlx.ConnectContext(ctx, "postgres", sourceURL.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = offline.Close() })
	if tx, err := restoreOfflineGuard(ctx, offline); !errors.Is(err, ErrCleanupPending) {
		if tx != nil {
			_ = tx.Rollback()
		}
		t.Fatal("backup accepted pending artifact deletion", err)
	}
	if n, err := (&Database{DB: offline}).CollectArtifactDeletions(ctx, artifactsRoot); err != nil || n != 1 {
		t.Fatal("draining synthetic deletion failed", n, err)
	}
	if _, err := os.Stat(filepath.Join(artifactsRoot, deletedPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("pending deletion did not remove its synthetic file")
	}
	if frozen, err := (&Database{DB: offline}).FreezeAutopilotHistory(ctx, history.Document.Task.ID, true); err != nil || !frozen.Frozen {
		t.Fatal("freezing synthetic published history failed", err)
	}
	var originalHistory []byte
	if err := offline.GetContext(ctx, &originalHistory, "SELECT document FROM autopilot_tasks WHERE id=$1", history.Document.Task.ID); err != nil {
		t.Fatal(err)
	}
	guard, err := restoreOfflineGuard(ctx, offline)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = guard.Rollback() }()
	const budgetSnapshotSQL = "SELECT jsonb_build_object('data',(SELECT to_jsonb(b) FROM storage_budget b WHERE id),'control',(SELECT to_jsonb(b) FROM control_budget b WHERE id),'run',(SELECT to_jsonb(b) FROM run_control_budget b WHERE id),'autopilot',(SELECT to_jsonb(b) FROM autopilot_control_budget b WHERE id))::text"
	var originalBudgets string
	if err := guard.GetContext(ctx, &originalBudgets, budgetSnapshotSQL); err != nil {
		t.Fatal(err)
	}

	// Dump while holding ownership; retain a private, checksummed file manifest.
	manifest := restoreFixtureManifest{Format: 1, Application: buildinfo.Current()}
	var dirty bool
	if err := guard.QueryRowContext(ctx, "SELECT version,dirty FROM schema_migrations").Scan(&manifest.SchemaVersion, &dirty); err != nil || dirty {
		t.Fatal("backup schema must be clean", err)
	}
	if err := guard.GetContext(ctx, &manifest.PostgreSQL, "SHOW server_version"); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, manifest.ExecutableSHA256, err = restoreFixtureDigest(executable); err != nil {
		t.Fatal(err)
	}
	dumpPath := filepath.Join(bundleRoot, "database.dump")
	restoreFixturePG(t, ctx, dumpTool, sourceURL, bundleRoot, "--format=custom", "--no-owner", "--no-privileges", "--file="+dumpPath)
	if err := os.Chmod(dumpPath, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, relative := range []string{".env", "launch.json", "certs/ca.pem", "certs/ca.key", relativeArtifact} {
		restoreFixtureCopy(t, sourceRoot, bundleRoot, relative)
	}
	for _, relative := range []string{"database.dump", ".env", "launch.json", "certs/ca.pem", "certs/ca.key", relativeArtifact} {
		size, digest, err := restoreFixtureDigest(filepath.Join(bundleRoot, relative))
		if err != nil {
			t.Fatal(err)
		}
		manifest.Files = append(manifest.Files, restoreFixtureFile{Path: relative, Bytes: size, SHA256: digest})
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleRoot, "manifest.json"), manifestBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restoreFixtureVerify(bundleRoot, manifest); err != nil {
		t.Fatal(err)
	}
	if err := guard.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := offline.Close(); err != nil {
		t.Fatal(err)
	}

	// Remove the original database and roots before the independent restoration.
	if err := os.RemoveAll(sourceRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ExecContext(ctx, "DROP DATABASE "+pq.QuoteIdentifier(sourceName)); err != nil {
		t.Fatal(err)
	}
	for _, file := range manifest.Files {
		restoreFixtureCopy(t, bundleRoot, destinationRoot, file.Path)
	}
	restoreFixtureCopy(t, bundleRoot, destinationRoot, "manifest.json")
	var restoredManifest restoreFixtureManifest
	data, err := os.ReadFile(filepath.Join(destinationRoot, "manifest.json"))
	if err != nil || json.Unmarshal(data, &restoredManifest) != nil {
		t.Fatal("restored manifest is unavailable")
	}
	if err := restoreFixtureVerify(destinationRoot, restoredManifest); err != nil {
		t.Fatal(err)
	}
	// Manifest verification rejects altered or missing bytes before restore.
	brokenManifest := restoredManifest
	brokenManifest.Files = append([]restoreFixtureFile(nil), restoredManifest.Files...)
	brokenManifest.Files[0].SHA256 = strings.Repeat("0", 64)
	if err := restoreFixtureVerify(destinationRoot, brokenManifest); err == nil {
		t.Fatal("corrupt bundle hash was accepted")
	}
	destination, err := sqlx.ConnectContext(ctx, "postgres", destinationURL.String())
	if err != nil {
		t.Fatal(err)
	}
	var tables int
	err = destination.GetContext(ctx, &tables, "SELECT count(*) FROM pg_tables WHERE schemaname='public'")
	_ = destination.Close()
	if err != nil || tables != 0 {
		t.Fatal("restore destination must be a fresh empty database", err)
	}
	restoreFixturePG(t, ctx, restoreTool, destinationURL, destinationRoot, "--dbname="+strings.TrimPrefix(destinationURL.Path, "/"), "--exit-on-error", "--single-transaction", "--no-owner", "--no-privileges", filepath.Join(destinationRoot, "database.dump"))
	restored, err := OpenExisting(destinationURL.String(), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restored.Close() })
	var version int
	if err := restored.DB.QueryRowContext(ctx, "SELECT version,dirty FROM schema_migrations").Scan(&version, &dirty); err != nil || dirty || version != restoredManifest.SchemaVersion {
		t.Fatal("restore changed schema version", err)
	}
	var server string
	if err := restored.DB.GetContext(ctx, &server, "SHOW server_version"); err != nil || server != restoredManifest.PostgreSQL {
		t.Fatal("restore version contract changed", err)
	}
	if _, digest, err := restoreFixtureDigest(executable); err != nil || digest != restoredManifest.ExecutableSHA256 {
		t.Fatal("restore executable differs from backup")
	}
	campaignAfter, err := NewCampaignStore(restored.DB, zerolog.Nop()).GetByID(ctx, campaignID)
	if err != nil || campaignAfter == nil || campaignAfter.ActiveRunID != runID || campaignAfter.TestsDone != 3 || campaignAfter.FindingsN != 1 || len(campaignAfter.RecordingIDs) != 1 || campaignAfter.RecordingIDs[0] != recordingID {
		t.Fatal("restored campaign relationships or counters differ", err)
	}
	var relations int
	if err := restored.DB.GetContext(ctx, &relations, "SELECT count(*) FROM findings f JOIN finding_occurrences o ON o.finding_id=f.id AND o.run_id=f.run_id JOIN campaign_runs r ON r.id=o.run_id JOIN campaign_recordings c ON c.campaign_id=r.campaign_id AND c.recording_id=f.seed_recording_id WHERE f.id=$1 AND r.id=$2 AND r.tests_done=3 AND r.status='FINISHED'", findingID, runID); err != nil || relations != 1 {
		t.Fatal("restored finding/run/recording links differ", err)
	}
	retry := receipt
	retry.ID = uuid.NewString()
	got, fresh, err := NewOperationStore(restored.DB).Claim(ctx, retry)
	if err != nil || fresh || got == nil || got.ID != receipt.ID || got.Status != receipt.Status || got.Kind != receipt.Kind || got.KeyHash != receipt.KeyHash || got.Fingerprint != receipt.Fingerprint || got.ResourceID != campaignID || !bytes.Equal(got.Result, receipt.Result) {
		t.Fatal("restored key did not return its original receipt", err)
	}
	var restoredHistory []byte
	if err := restored.DB.GetContext(ctx, &restoredHistory, "SELECT document FROM autopilot_tasks WHERE id=$1 AND document->>'history_frozen'='true' AND storage_reserve=''", history.Document.Task.ID); err != nil || !bytes.Equal(restoredHistory, originalHistory) {
		t.Fatal("full restore changed frozen history or its released reserve", err)
	}
	if old, err := restored.NewAutopilotStore().Save(ctx, history); err != nil || old != history.Receipt {
		t.Fatal("restored frozen history lost its receipt", err)
	}
	// Post-data triggers must be restored too, rather than bypassed permanently.
	_, insertErr := restored.DB.ExecContext(ctx, "INSERT INTO autopilot_tasks(id,create_key,document) SELECT $1::uuid,$2,jsonb_set(document,'{task,id}',to_jsonb(($1::uuid)::text)) FROM autopilot_tasks WHERE id=$3", uuid.NewString(), uuid.NewString(), history.Document.Task.ID)
	var state *pq.Error
	if !errors.As(insertErr, &state) || state.Code != "55000" || state.Message != "FFUUZZ_TASK_HISTORY_FROZEN" {
		t.Fatal("restored history guard did not reject an application INSERT")
	}
	assertBatchQuota(t, restored)
	var restoredBudgets string
	if err := restored.DB.GetContext(ctx, &restoredBudgets, budgetSnapshotSQL); err != nil || restoredBudgets != originalBudgets {
		t.Fatal("restore or receipt retry changed stored quota usage or limits", err)
	}
	var controls, counted int
	if err := restored.DB.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM run_controls WHERE retired_start_id IS NULL),used_rows FROM run_control_budget WHERE id").Scan(&controls, &counted); err != nil || controls != counted || counted != 1 {
		t.Fatal("restored run-control quota differs", err)
	}

	// Rebuild effective settings from restored bytes plus the captured overrides.
	t.Chdir(destinationRoot)
	var overrides struct {
		RPS     int `json:"rps_environment"`
		MaxBody int `json:"max_body_flag"`
	}
	launchData, err := os.ReadFile(filepath.Join(destinationRoot, "launch.json"))
	if err != nil || json.Unmarshal(launchData, &overrides) != nil {
		t.Fatal("restored launch overrides are unavailable")
	}
	t.Setenv("FFUUZZ_RPS", strconv.Itoa(overrides.RPS))
	settings, err := config.Load([]string{"-d", destinationURL.String(), "-o", filepath.Join(destinationRoot, "artifacts"), "-max-body", strconv.Itoa(overrides.MaxBody)})
	if err != nil {
		t.Fatalf("restored configuration could not load (%T); private values withheld", err)
	}
	if settings.DatabaseURI != destinationURL.String() || settings.ArtifactDir != filepath.Join(destinationRoot, "artifacts") || settings.RPS != 11 || settings.MaxBodyBytes != 4096 || settings.APIToken != syntheticSecret || settings.Storage.DatabaseRows != limits.DatabaseRows {
		t.Fatal("restored effective configuration differs; private values withheld")
	}
	caAfter, err := store.NewCertStore(settings.CertCache, settings.TLS, zerolog.Nop())
	if err != nil || !bytes.Equal(caAfter.RootCAPEM(), originalCA) {
		t.Fatal("restored CA identity differs")
	}
	if _, err := os.Stat(sourceRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("source root remained accessible")
	}

	// READY evidence must validate independently; missing/corrupt bytes stay explicit.
	restoredArtifacts := filepath.Join(destinationRoot, "artifacts")
	verified, err := artifactio.ReadVerified(ctx, restoredArtifacts, artifactPath, artifact.SizeBytes, artifact.SHA256)
	if err != nil || !bytes.Equal(verified, payload) {
		t.Fatal("restored artifact failed integrity verification")
	}
	for _, scenario := range []string{"corrupt", "missing"} {
		t.Run(scenario, func(t *testing.T) {
			path := filepath.Join(restoredArtifacts, artifactPath)
			if scenario == "corrupt" {
				corrupt := bytes.Clone(payload)
				corrupt[0] ^= 1
				if err := os.WriteFile(path, corrupt, 0o600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if _, err := artifactio.ReadVerified(ctx, restoredArtifacts, artifactPath, artifact.SizeBytes, artifact.SHA256); err == nil {
				t.Fatal("invalid restored evidence was accepted")
			}
			if err := artifactio.Write(ctx, restoredArtifacts, artifactPath, payload); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Log("Synthetic offline dump/restore passed: independent roots, relationships, receipts, quotas, private configuration/CA and artifact integrity.")
}
