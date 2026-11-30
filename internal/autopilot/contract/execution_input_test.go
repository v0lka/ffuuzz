package contract_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot/contract"
)

func TestPrivateExecutionInputIntegrityAndBounds(t *testing.T) {
	id := uuid.NewString()
	exchange := json.RawMessage(`{"request":{"body_b64":"AP8="}}`)
	digest := sha256.Sum256(exchange)
	session, _ := json.Marshal(map[string]any{"id": id, "kind": "scenario", "entries": []json.RawMessage{exchange}})
	input := contract.ExecutionInput{SchemaVersion: 1, TaskID: uuid.NewString(), InventoryID: uuid.NewString(), ConstraintsRef: uuid.NewString(), Recordings: []contract.ExecutionRecording{{ID: id, Kind: "scenario", Session: session, ExchangeIDs: []string{uuid.NewString()}, ExchangeSequences: []int{4}, ExchangeSHA256: []string{hex.EncodeToString(digest[:])}}}}
	raw, _ := json.Marshal(input)
	if _, err := contract.ParseExecutionInput(raw); err != nil {
		t.Fatal(err)
	}
	input.Recordings[0].ExchangeSHA256[0] = "mismatched"
	raw, _ = json.Marshal(input)
	if _, err := contract.ParseExecutionInput(raw); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("private payload integrity ignored", err)
	}
	input.Recordings[0].ExchangeSequences = nil
	raw, _ = json.Marshal(input)
	if _, err := contract.ParseExecutionInput(raw); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal("order provenance omitted", err)
	}
}
