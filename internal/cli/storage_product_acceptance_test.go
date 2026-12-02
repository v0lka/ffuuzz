package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/db"
)

// Run maintenance through the shipped command parser with isolated settings.
func productStorage(binary, dsn, dir string, args ...string) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, append([]string{"storage"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(productEnvironment(), "FFUUZZ_DATABASE_URI="+dsn, "FFUUZZ_ARTIFACT_DIR="+filepath.Join(dir, "artifacts"))
	var out, diagnostic bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diagnostic
	err := cmd.Run()
	return out.Bytes(), diagnostic.String(), err
}

// Real CLI calls preserve shared evidence on run deletion, reject a live runtime,
// and leave failed file cleanup for the next ordinary application startup.
func exerciseProductHistory(t *testing.T, p *productProcess, binary, dsn, dir, campaign, keptCampaign, run, finding string) {
	t.Helper()
	if _, diagnostic, err := productStorage(binary, dsn, dir, "-delete-campaign", campaign); err == nil || !strings.Contains(diagnostic, "stop the FFUUZZ runtime") {
		t.Fatal("history maintenance ignored a live owner", diagnostic, err)
	}
	p.stop(t)
	preview, diagnostic, err := productStorage(binary, dsn, dir, "-delete-campaign", campaign)
	var summary db.HistoryDeletion
	if err != nil || json.Unmarshal(preview, &summary) != nil || summary.Applied || summary.Runs != 2 || summary.Findings == 0 {
		t.Fatal("history preview failed", summary, diagnostic, err)
	}
	data, diagnostic, err := productStorage(binary, dsn, dir, "-delete-run", run, "-apply")
	if err != nil || json.Unmarshal(data, &summary) != nil || !summary.Applied || summary.Runs != 1 || summary.Findings != 0 {
		t.Fatal("run history deletion failed", summary, diagnostic, err)
	}
	file := filepath.Join(dir, "artifacts", campaign, finding+".json")
	if _, err := os.Stat(file); err != nil {
		t.Fatal("run deletion removed shared evidence", err)
	}
	// A directory in place of a proof simulates a recoverable filesystem failure.
	if err := os.Rename(file, file+".saved"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := os.Stat(file + ".saved"); err == nil {
			_ = os.Remove(file)
			_ = os.Rename(file+".saved", file)
		}
	})
	if err := os.Mkdir(file, 0700); err != nil {
		t.Fatal(err)
	}
	data, diagnostic, err = productStorage(binary, dsn, dir, "-delete-campaign", campaign, "-apply")
	if err == nil || json.Unmarshal(data, &summary) != nil || !summary.Applied || summary.PendingArtifacts == 0 || !strings.Contains(diagnostic, "file cleanup is pending") {
		t.Fatal("committed deletion lost its pending cleanup", summary, diagnostic, err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file+".saved", file); err != nil {
		t.Fatal(err)
	}
	p = startProduct(t, binary, dsn, dir)
	p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+campaign, nil, http.StatusNotFound, nil)
	p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+keptCampaign, nil, http.StatusOK, nil)
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("startup retained a committed evidence deletion", err)
	}
	p.stop(t)
	if _, diagnostic, err := productStorage(binary, dsn, dir, "-retry-artifact-deletions", "-apply"); err != nil {
		t.Fatal("cleanup retry failed after recovery", diagnostic, err)
	}
	t.Log("CLI previews, run deletion, committed cleanup failure and startup recovery passed")
}
