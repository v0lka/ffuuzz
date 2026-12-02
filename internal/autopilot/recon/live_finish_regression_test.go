package recon

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

// The owned response retained only synthetic references and result structure.
// Its natural-language summary was replaced; reasoning and messages are absent.
//
//go:embed testdata/live_partial_empty_limitations.json
var livePartialEmptyLimitations []byte

func TestLiveReconPartialWithEmptyLimitationsFailsBeforeFactualValidation(t *testing.T) {
	var evidence struct {
		Answer json.RawMessage `json:"answer"`
	}
	if json.Unmarshal(livePartialEmptyLimitations, &evidence) != nil {
		t.Fatal("invalid sanitized finish evidence")
	}
	var answer contract.RoleResult
	if json.Unmarshal(evidence.Answer, &answer) != nil || answer.Outcome != "partial" || len(answer.Limitations) != 0 {
		t.Fatal("evidence no longer reproduces the actual envelope postcondition failure")
	}
	if _, err := roles.ParseResult("recon", string(evidence.Answer)); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal("native finish accepted partial without a concrete limitation", err)
	}
	host, store, manifest, input, _ := reconFixture(t)
	before := store.reads
	if err := host.ValidateResult(context.Background(), manifest.TaskID, input, &answer); !errors.Is(err, contract.ErrRoleResult) || store.reads != before {
		t.Fatal("invalid finish reached snapshot/reference validation", err, store.reads-before)
	}
	decoded, err := roles.DecodeData("recon", answer.Data)
	if err != nil {
		t.Fatal("the original failure was not ReconData grammar", err)
	}
	data := decoded.(*roles.ReconData)
	if len(data.OperationRefs) != 1 || len(data.ExchangeRefs) != 1 || len(data.SetupDependencies) != 0 || len(data.Coverage.UsableOperationRefs) != 1 || data.Coverage.UsableOperationRefs[0] != data.OperationRefs[0] || len(data.Coverage.MissingInputs) != 0 {
		t.Fatal("sanitized evidence lost the actual bounded reference structure")
	}
	// Ground both controls in a synthetic immutable inventory with those exact
	// observed reference identities. This tests factual admission; it does not
	// infer membership from the truncated provider archive.
	manifest.Recordings[0].Kind, manifest.Recordings[0].EntryCount, manifest.Recordings[0].SelectedCount = "independent", 1, 1
	manifest.Operations = []Operation{{ID: data.OperationRefs[0], Origin: "http://fixture.test:80", Method: "GET", Path: "/[segment]", ExchangeRefs: []string{data.ExchangeRefs[0]}, Usable: true}}
	manifest.Exchanges = []Exchange{{ID: data.ExchangeRefs[0], RecordingID: manifest.Recordings[0].ID, OperationID: data.OperationRefs[0], Sequence: 0, Status: 200, InScope: true}}
	replaceManifest(t, store, manifest)
	immutable := bytes.Clone(store.snapshot.Content)
	for _, outcome := range []string{"ready", "partial"} {
		control := answer
		control.Outcome = outcome
		control.Limitations = []string{}
		if outcome == "partial" {
			control.Limitations = []string{"The saved capture cannot establish behavior beyond its recorded exchanges"}
		}
		parsed, err := roles.ParseResult("recon", string(fixtureJSON(t, control)))
		if err != nil {
			t.Fatal("explicit valid outcome control failed the native result contract", outcome, err)
		}
		if err := host.ValidateResult(context.Background(), manifest.TaskID, input, parsed); err != nil {
			t.Fatal("valid outcome control lost grounded reference admission", outcome, err)
		}
	}
	if !bytes.Equal(immutable, store.snapshot.Content) || answer.Outcome != "partial" || len(answer.Limitations) != 0 {
		t.Fatal("validation repaired the original invalid answer or rewrote immutable facts")
	}
}

func TestReconProfileMakesFinishOutcomePostconditionsExplicit(t *testing.T) {
	profiles, err := roles.LoadProfiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, phrase := range []string{"at least one concrete nonblank limitation", "partial` with `limitations: []` is invalid", "read-only goal does not require new HTTP traffic", "at least one concrete nonblank question", "Never invent a limitation or question"} {
		if !strings.Contains(profiles["recon"].Body, phrase) {
			t.Fatal("Recon finish guidance lost an explicit outcome postcondition", phrase)
		}
	}
}
