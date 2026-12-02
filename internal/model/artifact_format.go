package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
)

const ArtifactSchemaVersion = 2

// Persist one canonical version; a decimal string preserves all 64 seed bits in clients.
func (p ArtifactPayload) MarshalJSON() ([]byte, error) {
	if p.SchemaVersion < 0 || p.SchemaVersion > ArtifactSchemaVersion {
		return nil, errors.New("unsupported artifact schema version")
	}
	type plain ArtifactPayload
	p.SchemaVersion = ArtifactSchemaVersion
	return json.Marshal(plain(p))
}

// Legacy artifacts used an unversioned numeric seed. Future formats fail explicitly.
func (p *ArtifactPayload) UnmarshalJSON(data []byte) error {
	type plain ArtifactPayload
	var next ArtifactPayload
	wire := struct {
		*plain
		Seed json.RawMessage `json:"mutation_seed"`
	}{plain: (*plain)(&next)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if next.SchemaVersion < 0 || next.SchemaVersion > ArtifactSchemaVersion {
		return errors.New("unsupported artifact schema version")
	}
	if len(wire.Seed) > 0 {
		seed := string(bytes.TrimSpace(wire.Seed))
		if len(seed) > 0 && seed[0] == '"' {
			if err := json.Unmarshal(wire.Seed, &seed); err != nil {
				return err
			}
		} else if next.SchemaVersion >= 2 {
			return errors.New("artifact seed must be a decimal string")
		}
		value, err := strconv.ParseInt(seed, 10, 64)
		if err != nil {
			return errors.New("invalid artifact seed")
		}
		next.MutationSeed = value
	}
	*p = next
	return nil
}
