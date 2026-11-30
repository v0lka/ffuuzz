package contract

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"

	"github.com/google/uuid"
)

// ErrExecutionInputsUnavailable permits a fresh metadata-only inventory for
// read-only Recon. It never permits execution from mutable recording IDs.
var ErrExecutionInputsUnavailable = errors.New("immutable execution inputs are unavailable")

// ExecutionInput is private retained traffic. It must never be returned by a
// model tool or a transport projection. Positions in the parallel exchange
// arrays identify the original session entries; setup/target selection belongs
// to the later frozen Fuzzer draft.
type ExecutionInput struct {
	SchemaVersion  int                  `json:"schema_version"`
	TaskID         string               `json:"task_id"`
	InventoryID    string               `json:"inventory_id"`
	ConstraintsRef string               `json:"constraints_ref"`
	Recordings     []ExecutionRecording `json:"recordings"`
}

type ExecutionRecording struct {
	ID                string          `json:"id"`
	Kind              string          `json:"kind"`
	Session           json.RawMessage `json:"session"`
	ExchangeIDs       []string        `json:"exchange_ids"`
	ExchangeSequences []int           `json:"exchange_sequences"`
	ExchangeSHA256    []string        `json:"exchange_sha256"`
}

// ReconExecutionReader captures metadata and complete private sessions from one
// database snapshot. Metadata-only readers remain useful for read-only Recon.
type ReconExecutionReader interface {
	ReadReconExecution(context.Context, []string) (ReconMetadata, []ExecutionRecording, error)
}

// ParseExecutionInput checks bounded private provenance without importing the
// execution model. Concrete adapters additionally validate their session type.
func ParseExecutionInput(raw []byte) (*ExecutionInput, error) {
	if len(raw) == 0 || len(raw) > MaxSnapshotBytes {
		return nil, ErrInvalid
	}
	var input ExecutionInput
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF || input.SchemaVersion != 1 || !executionID(input.TaskID) || !executionID(input.InventoryID) || !executionID(input.ConstraintsRef) || len(input.Recordings) == 0 || len(input.Recordings) > MaxReconRecordings {
		return nil, ErrInvalid
	}
	recordings, exchanges := map[string]bool{}, map[string]bool{}
	count := 0
	for _, recording := range input.Recordings {
		if !executionID(recording.ID) || recordings[recording.ID] || recording.Kind != "independent" && recording.Kind != "scenario" || len(recording.ExchangeIDs) == 0 || len(recording.ExchangeIDs) != len(recording.ExchangeSHA256) || len(recording.ExchangeIDs) != len(recording.ExchangeSequences) {
			return nil, ErrInvalid
		}
		recordings[recording.ID] = true
		var session struct {
			ID      string            `json:"id"`
			Kind    string            `json:"kind"`
			Entries []json.RawMessage `json:"entries"`
		}
		if json.Unmarshal(recording.Session, &session) != nil || session.ID != recording.ID || session.Kind != recording.Kind || len(session.Entries) != len(recording.ExchangeIDs) {
			return nil, ErrInvalid
		}
		for i, id := range recording.ExchangeIDs {
			count++
			if count > MaxReconExchanges || !executionID(id) || exchanges[id] || recording.ExchangeSequences[i] < 0 || i > 0 && recording.ExchangeSequences[i] <= recording.ExchangeSequences[i-1] {
				return nil, ErrInvalid
			}
			exchanges[id] = true
			digest := sha256.Sum256(session.Entries[i])
			if recording.ExchangeSHA256[i] != hex.EncodeToString(digest[:]) {
				return nil, ErrConflict
			}
		}
	}
	return &input, nil
}

func executionID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}
