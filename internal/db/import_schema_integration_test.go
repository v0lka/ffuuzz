package db

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/operations"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func TestLiveImportedSchemaHintsSurviveReloadAndReplay(t *testing.T) {
	d := performanceDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	logger := zerolog.Nop()
	calls := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if !strings.HasPrefix(r.URL.Path, "/items/;id=") || r.URL.Query().Get("filter") == "" {
			t.Error("persisted request lost its wire framing", r.RequestURI)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()

	// The production operation writes real JSONB through the recording store.
	store := d.NewRecordingStore(logger)
	service := operations.NewEphemeral(operations.Config{Recordings: store})
	defer func() { _ = service.Close(context.Background()) }()
	spec := `{"openapi":"3.1.1","info":{"title":"durability","version":"1"},"paths":{"/items/{id}":{"get":{"parameters":[{"name":"id","in":"path","required":true,"style":"matrix","schema":{"type":"integer","minimum":1,"maximum":10},"example":5},{"name":"filter","in":"query","content":{"application/json":{"schema":{"type":"string","enum":["original"]},"example":"original"}}}],"responses":{"204":{"description":"ok"}}}}}}`
	in := operations.ImportInput{Format: "openapi", Data: spec, BaseURL: target.URL}
	rows, _, err := operations.PrepareImportContext(ctx, in)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM recordings WHERE id=$1`, rows[0].ID) })
	for pass := 0; pass < 2; pass++ {
		result, err := service.Import(ctx, in)
		if err != nil || result.Failed != 0 || result.Total != 1 || result.Imported != 1-pass || result.Skipped != pass {
			t.Fatal("durable import is not idempotent", result, err)
		}
	}
	if calls != 0 {
		t.Fatal("import sent HTTP traffic", calls)
	}

	// A fresh store instance reads serialized hints instead of the importer objects.
	loaded, err := NewRecordingStore(d.DB, logger).GetByID(ctx, rows[0].ID, true, 0)
	if err != nil || loaded == nil || len(loaded.Entries) != 1 {
		t.Fatal(loaded, err)
	}
	ex := loaded.Entries[0]
	if !reflect.DeepEqual(ex.Request.SchemaHints, rows[0].Entries[0].Request.SchemaHints) {
		t.Fatal("JSONB changed schema hints", ex.Request.SchemaHints)
	}
	if len(ex.Request.SchemaHints) != 2 || ex.Request.SchemaHints[0].PathStyle != "matrix" || ex.Request.SchemaHints[0].SerializedValue != ";id=5" || ex.Request.SchemaHints[1].ContentType != "application/json" {
		t.Fatal("wire metadata is missing", ex.Request.SchemaHints)
	}
	for _, hint := range ex.Request.SchemaHints {
		t.Run(fmt.Sprint(hint.Location), func(t *testing.T) {
			candidate := model.CloneExchange(ex)
			candidate.Request.SchemaHints = []model.ParameterHint{hint}
			changed := (&mutate.SchemaAwareMutator{}).Mutate(candidate, rand.New(rand.NewSource(4)), 1)
			if changed.Status != mutate.MutationApplied {
				t.Fatal("loaded hint is not applicable", changed)
			}
			out := replayer.New(nil, logger).ReplayExchange(ctx, changed.Exchange, target.URL, nil)
			if out.Err != nil || out.StatusCode != http.StatusNoContent {
				t.Fatal("loaded mutation cannot be replayed", out)
			}
		})
	}
	if calls != 2 {
		t.Fatal("unexpected replay count", calls)
	}
}
