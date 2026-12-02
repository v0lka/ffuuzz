package autopilotadapter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
)

// captureAutopilotExecution publishes private bytes before the model-facing
// inventory. A failed second publication can leave only an inaccessible orphan;
// no inventory points to partially captured or mutable traffic.
func captureAutopilotExecutionAt(ctx context.Context, service *autopilot.TaskService, reader contract.ReconExecutionReader, taskID, inventoryID, ref, constraintsRef string, recordingIDs []string, expiresAt time.Time) (contract.ReconMetadata, string, string, error) {
	if saved, err := service.GetSnapshot(ctx, taskID, ref); err == nil {
		if saved.Kind != "execution_input" || !saved.Available || !saved.ExpiresAt.After(time.Now()) {
			return contract.ReconMetadata{}, "", "", contract.ErrConflict
		}
		input, err := contract.ParseExecutionInput(saved.Content)
		if err != nil || input.TaskID != taskID || input.InventoryID != inventoryID || input.ConstraintsRef != constraintsRef {
			return contract.ReconMetadata{}, "", "", contract.ErrConflict
		}
		metadata, err := executionMetadata(input.Recordings, recordingIDs)
		return metadata, ref, saved.SHA256, err
	} else if !errors.Is(err, contract.ErrNotFound) {
		return contract.ReconMetadata{}, "", "", err
	}
	metadata, recordings, err := reader.ReadReconExecution(ctx, append([]string(nil), recordingIDs...))
	if err != nil {
		return contract.ReconMetadata{}, "", "", err
	}
	if err := validateExecutionProjection(metadata, recordings, recordingIDs); err != nil {
		return contract.ReconMetadata{}, "", "", err
	}
	input := contract.ExecutionInput{SchemaVersion: 1, TaskID: taskID, InventoryID: inventoryID, ConstraintsRef: constraintsRef, Recordings: recordings}
	content, err := json.Marshal(input)
	if err != nil {
		return contract.ReconMetadata{}, "", "", contract.ErrInvalid
	}
	if len(content) > contract.MaxSnapshotBytes {
		return contract.ReconMetadata{}, "", "", fmt.Errorf("%w: %w", contract.ErrExecutionInputsUnavailable, contract.ErrLimit)
	}
	if _, err := contract.ParseExecutionInput(content); err != nil {
		return contract.ReconMetadata{}, "", "", err
	}
	if cap := time.Now().Add(24 * time.Hour); expiresAt.After(cap) {
		expiresAt = cap
	}
	if err := service.PutSnapshot(ctx, contract.Snapshot{ID: ref, TaskID: taskID, Kind: "execution_input", Content: content, ExpiresAt: expiresAt}); err != nil {
		return contract.ReconMetadata{}, "", "", err
	}
	digest := sha256.Sum256(content)
	return metadata, ref, hex.EncodeToString(digest[:]), nil
}

func executionMetadata(recordings []contract.ExecutionRecording, selected []string) (contract.ReconMetadata, error) {
	metadata := contract.ReconMetadata{Recordings: []contract.ReconRecording{}, Exchanges: []contract.ReconExchange{}}
	for _, recording := range recordings {
		var session model.RecordingSession
		if json.Unmarshal(recording.Session, &session) != nil || len(recording.ExchangeIDs) != len(session.Entries) || len(recording.ExchangeSequences) != len(session.Entries) {
			return metadata, contract.ErrConflict
		}
		metadata.Recordings = append(metadata.Recordings, contract.ReconRecording{ID: recording.ID, Kind: recording.Kind, Scheme: session.Target.Scheme, Host: session.Target.Host, Port: session.Target.Port, EntryCount: len(session.Entries)})
		for i, entry := range session.Entries {
			metadata.Exchanges = append(metadata.Exchanges, contract.ReconExchange{ID: recording.ExchangeIDs[i], RecordingID: recording.ID, Sequence: recording.ExchangeSequences[i], Method: entry.Request.Method, Path: entry.Request.Path, Status: entry.Response.Status})
		}
	}
	return metadata, validateExecutionProjection(metadata, recordings, selected)
}

// The private capture and the public inventory must describe the same source
// version, including the concrete exchange identities and recorded ordering.
func validateExecutionProjection(metadata contract.ReconMetadata, recordings []contract.ExecutionRecording, selected []string) error {
	if metadata.Truncated || len(metadata.Recordings) != len(selected) || len(recordings) != len(selected) {
		return contract.ErrConflict
	}
	wanted := map[string]bool{}
	for _, id := range selected {
		if !canonicalID(id) || wanted[id] {
			return contract.ErrInvalid
		}
		wanted[id] = true
	}
	sources := map[string]contract.ReconRecording{}
	for _, recording := range metadata.Recordings {
		if !wanted[recording.ID] || sources[recording.ID].ID != "" || recording.Oversized {
			return contract.ErrConflict
		}
		sources[recording.ID] = recording
	}
	exchanges := map[string]contract.ReconExchange{}
	for _, exchange := range metadata.Exchanges {
		if exchange.Oversized || exchanges[exchange.ID].ID != "" {
			return contract.ErrConflict
		}
		exchanges[exchange.ID] = exchange
	}
	seen, count := map[string]bool{}, 0
	for _, recording := range recordings {
		metadataRecording, exists := sources[recording.ID]
		if !exists || seen[recording.ID] {
			return contract.ErrConflict
		}
		seen[recording.ID] = true
		var session model.RecordingSession
		if json.Unmarshal(recording.Session, &session) != nil || session.ID != recording.ID || string(session.Kind) != recording.Kind || recording.Kind != metadataRecording.Kind || session.Target.Scheme != metadataRecording.Scheme || session.Target.Host != metadataRecording.Host || session.Target.Port != metadataRecording.Port || len(session.Entries) != metadataRecording.EntryCount || len(recording.ExchangeIDs) != len(session.Entries) || len(recording.ExchangeSequences) != len(session.Entries) {
			return contract.ErrConflict
		}
		for i, entry := range session.Entries {
			exchange, exists := exchanges[recording.ExchangeIDs[i]]
			if !exists || exchange.RecordingID != recording.ID || exchange.Sequence != recording.ExchangeSequences[i] || exchange.Method != entry.Request.Method || exchange.Path != entry.Request.Path || exchange.Status != entry.Response.Status {
				return contract.ErrConflict
			}
			delete(exchanges, exchange.ID)
			count++
		}
	}
	if len(exchanges) != 0 || count != len(metadata.Exchanges) {
		return contract.ErrConflict
	}
	return nil
}
