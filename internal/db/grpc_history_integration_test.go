package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// All fixtures use the explicitly configured disposable acceptance database.
func TestLiveGRPCHistoryDurabilityRedactionQuotaAndRecovery(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	store := NewGRPCHistoryStore(d.DB)
	var before, after struct {
		Bytes int64 `db:"bytes"`
		Rows  int64 `db:"rows"`
	}
	if err := d.DB.Get(&before, `SELECT used_bytes AS bytes,used_rows AS rows FROM storage_budget`); err != nil {
		t.Fatal(err)
	}
	var maximum int64
	if err := d.DB.Get(&maximum, `SELECT max_bytes FROM storage_budget`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`UPDATE storage_budget SET max_bytes=$1`, maximum) })
	id := uuid.NewString()
	created := time.Now().UTC()
	campaign := map[string]any{"id": id, "status": "RUNNING", "_reserve": strings.Repeat(" ", 1024)}
	data, _ := json.Marshal(campaign)
	if err := store.Save(ctx, model.GRPCObject{ID: id, Kind: "campaign", Status: "RUNNING", CreatedAt: created, Data: data}); err != nil {
		t.Fatal(err)
	}
	recording := model.GRPCRecording{ID: uuid.NewString(), CreatedAt: created, TargetURL: "https://private.invalid", RequestCount: 1, RequestBytes: 6, Exchange: model.GRPCExchange{Method: "/history.S/Call", Requests: []model.GRPCMessage{{Payload: []byte("SECRET")}}, ResponseHeaders: map[string][][]byte{"authorization": {[]byte("PRIVATE_AUTH")}}}}
	data, _ = json.Marshal(recording)
	rawRecord := string(data)
	if err := store.Save(ctx, model.GRPCObject{ID: recording.ID, Kind: "recording", CreatedAt: created, Data: data}); err != nil {
		t.Fatal(err)
	}
	finding := model.GRPCFinding{ID: uuid.NewString(), CampaignID: id, Confirmed: true, Control: model.GRPCReplayInput{RequestJSON: "PRIVATE_SEED"}, Candidate: model.GRPCReplayInput{RequestJSON: "PRIVATE_MUTATION"}, Evidence: recording.Exchange}
	data, _ = json.Marshal(finding)
	if err := store.Save(ctx, model.GRPCObject{ID: finding.ID, Kind: "finding", ParentID: id, CreatedAt: created, Data: data}); err != nil {
		t.Fatal(err)
	}
	loaded, err := NewGRPCHistoryStore(d.DB).Get(ctx, "recording", recording.ID)
	if err != nil || loaded == nil || !jsonEqual(loaded.Data, []byte(rawRecord)) {
		t.Fatal("private evidence lost", loaded, err)
	}
	for _, kind := range []string{"recording", "finding"} {
		rows, err := store.List(ctx, kind, "", 20, 0)
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		preview := string(rows[0].Data)
		for _, private := range []string{"PRIVATE_", "payload_b64", "response_headers", "target_url", "candidate", "control", "evidence"} {
			if strings.Contains(preview, `"`+private+`"`) || private == "PRIVATE_" && strings.Contains(preview, private) {
				t.Fatal("SQL page retained private evidence", kind, private)
			}
		}
	}
	if rows, err := store.List(ctx, "finding", uuid.NewString(), 20, 0); err != nil || len(rows) != 0 {
		t.Fatal("parent filter failed", rows, err)
	}
	if _, err := store.List(ctx, "finding", "", 51, 0); err == nil {
		t.Fatal("unbounded history page")
	}
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes`); err != nil {
		t.Fatal(err)
	}
	// The reserved terminal space allows interrupted-state recovery at full quota.
	if err := store.Recover(ctx); err != nil {
		t.Fatal("recovery failed at full quota", err)
	}
	recovered, err := store.Get(ctx, "campaign", id)
	if err != nil || recovered.Status != "INTERRUPTED" || strings.Contains(string(recovered.Data), "_reserve") {
		t.Fatal(recovered, err)
	}
	var legacy model.GRPCCampaign
	if err := json.Unmarshal(recovered.Data, &legacy); err != nil || legacy.Run != nil || legacy.CompletionReason != model.RunProcessInterrupted || legacy.FinishedAt == nil {
		t.Fatal("legacy recovery lost its reason or invented run inputs", legacy, err)
	}
	if err := d.DB.Get(&after, `SELECT used_bytes AS bytes,used_rows AS rows FROM storage_budget`); err != nil || after.Rows != before.Rows+3 {
		t.Fatal(after, err)
	}
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes`); err != nil {
		t.Fatal(err)
	}
	err = store.Save(ctx, model.GRPCObject{ID: uuid.NewString(), Kind: "recording", CreatedAt: created, Data: json.RawMessage(`{"private":"not admitted"}`)})
	if !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal("quota bypass", err)
	}
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=$1`, maximum); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"019_grpc_history.down.sql", "019_grpc_history.up.sql"} {
		source, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.DB.Exec(string(source)); err != nil {
			t.Fatal(name, err)
		}
	}
	if err := d.DB.Get(&after, `SELECT used_bytes AS bytes,used_rows AS rows FROM storage_budget`); err != nil || after != before {
		t.Fatal("rollback quota drift", before, after, err)
	}
}

func jsonEqual(a, b []byte) bool {
	var left, right any
	if json.Unmarshal(a, &left) != nil || json.Unmarshal(b, &right) != nil {
		return false
	}
	l, _ := json.Marshal(left)
	r, _ := json.Marshal(right)
	return string(l) == string(r)
}

// Duplicate publication, missing parents and quota failures preserve the atomic aggregate.
func TestLiveGRPCFindingPublicationIsAtomicAndIdempotent(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	store := NewGRPCHistoryStore(d.DB)
	campaign := model.GRPCObject{ID: uuid.NewString(), Kind: "campaign", Status: "RUNNING", CreatedAt: time.Now(), Data: json.RawMessage(`{"findings":0}`)}
	if err := store.Save(ctx, campaign); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM grpc_objects WHERE id=$1 OR parent_id=$1`, campaign.ID) })
	finding := model.GRPCObject{ID: uuid.NewString(), Kind: "finding", ParentID: campaign.ID, Status: "CONFIRMED", CreatedAt: time.Now(), Data: json.RawMessage(`{"confirmed":true}`)}
	for range 2 {
		if err := store.Save(ctx, finding); err != nil {
			t.Fatal(err)
		}
	}
	// Updating reproduction evidence is not another discovery.
	initial := finding
	finding.Data = json.RawMessage(`{"confirmed":true,"reproduced":true,"reproduction_calls":9}`)
	if err := store.Save(ctx, finding); err != nil {
		t.Fatal(err)
	}
	legacyReproduction := finding
	// A new attempt can fail earlier than the previous successful comparison.
	finding.Data = json.RawMessage(`{"confirmed":true,"reproduced":null,"reproduction_calls":3,"reproduction_revision":1}`)
	if err := store.Save(ctx, finding); err != nil {
		t.Fatal(err)
	}
	if row, err := store.Get(ctx, "finding", finding.ID); err != nil || row == nil || !jsonEqual(row.Data, finding.Data) {
		t.Fatal("shorter reproduction result was lost", row, err)
	}
	// A delayed pre-versioned acknowledgement cannot undo the new attempt.
	if err := store.Save(ctx, legacyReproduction); err != nil {
		t.Fatal(err)
	}
	if row, err := store.Get(ctx, "finding", finding.ID); err != nil || row == nil || !jsonEqual(row.Data, finding.Data) {
		t.Fatal("legacy acknowledgement erased the new attempt", row, err)
	}
	previousAttempt := finding
	finding.Data = json.RawMessage(`{"confirmed":true,"reproduced":false,"reproduction_calls":1,"reproduction_revision":2}`)
	for _, update := range []model.GRPCObject{finding, finding, previousAttempt} {
		if err := store.Save(ctx, update); err != nil {
			t.Fatal(err)
		}
	}
	if row, err := store.Get(ctx, "finding", finding.ID); err != nil || row == nil || !jsonEqual(row.Data, finding.Data) {
		t.Fatal("stale revision erased the latest reproduction", row, err)
	}
	check := func(want int) {
		t.Helper()
		row, err := store.Get(ctx, "campaign", campaign.ID)
		if err != nil || row == nil {
			t.Fatal(row, err)
		}
		var data struct {
			Findings int `json:"findings"`
		}
		if err := json.Unmarshal(row.Data, &data); err != nil || data.Findings != want {
			t.Fatal("finding counter mismatch", data, err)
		}
	}
	// An initial-publication ACK may arrive after a user reproduced the committed finding.
	if err := store.Save(ctx, initial); err != nil {
		t.Fatal(err)
	}
	if row, err := store.Get(ctx, "finding", finding.ID); err != nil || row == nil || !jsonEqual(row.Data, finding.Data) {
		t.Fatal("late initial acknowledgement erased reproduction", row, err)
	}
	check(1)
	conflicting := finding
	conflicting.ParentID = uuid.NewString()
	if err := store.Save(ctx, conflicting); !errors.Is(err, model.ErrGRPCIdentityConflict) {
		t.Fatal("parent identity was overwritten", err)
	}
	orphan := finding
	orphan.ID = uuid.NewString()
	orphan.ParentID = uuid.NewString()
	if err := store.Save(ctx, orphan); !errors.Is(err, model.ErrGRPCNotFound) {
		t.Fatal("orphan admitted", err)
	}
	if row, err := store.Get(ctx, "finding", orphan.ID); err != nil || row != nil {
		t.Fatal("partial publication survived rollback", row, err)
	}
	var maximum int64
	if err := d.DB.Get(&maximum, `SELECT max_bytes FROM storage_budget`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`UPDATE storage_budget SET max_bytes=$1`, maximum) })
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes`); err != nil {
		t.Fatal(err)
	}
	rejected := finding
	rejected.ID = uuid.NewString()
	if err := store.Save(ctx, rejected); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal("quota not enforced", err)
	}
	if row, err := store.Get(ctx, "finding", rejected.ID); err != nil || row != nil {
		t.Fatal("rejected finding survived", row, err)
	}
	check(1)
}
