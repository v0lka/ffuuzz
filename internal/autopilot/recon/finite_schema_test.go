package recon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

type finiteSnapshotStore map[string]contract.Snapshot

func (s finiteSnapshotStore) GetSnapshot(_ context.Context, taskID, id string) (*contract.Snapshot, error) {
	snapshot, found := s[id]
	if !found || snapshot.TaskID != taskID {
		return nil, contract.ErrNotFound
	}
	snapshot.Content = append([]byte(nil), snapshot.Content...)
	return &snapshot, nil
}

func TestReconFiniteSchemaBindsOnlyImmutableSnapshotsAndKeepsAllPageSizes(t *testing.T) {
	for _, count := range []int{2, 64} {
		t.Run(string(fixtureJSON(t, count)), func(t *testing.T) {
			taskID, constraintID := uuid.NewString(), uuid.NewString()
			store := finiteSnapshotStore{}
			input := roles.RoleInput{Sources: []roles.Source{}}
			selected := []string{}
			for range count {
				id := uuid.NewString()
				manifest := Manifest{SchemaVersion: 1, TaskID: taskID, ConstraintsRef: constraintID,
					Recordings: []Recording{{ID: uuid.NewString(), Kind: "independent", Complete: true}}, Operations: []Operation{}, Exchanges: []Exchange{}, Gaps: []Gap{}}
				raw := fixtureJSON(t, manifest)
				digest := sha256.Sum256(raw)
				store[id] = contract.Snapshot{ID: id, TaskID: taskID, Kind: "input", Content: raw, SHA256: hex.EncodeToString(digest[:]), Available: true, ExpiresAt: time.Now().Add(time.Hour)}
				input.Sources = append(input.Sources, roles.Source{Kind: "snapshot", ID: id})
				selected = append(selected, id)
			}
			resultID := uuid.NewString()
			if count < 64 {
				input.Sources = append(input.Sources, roles.Source{Kind: "step_result", ID: resultID})
			}
			host, err := New(store)
			if err != nil {
				t.Fatal(err)
			}
			bound, err := host.Tools(context.Background(), taskID, input)
			if err != nil || len(bound) != 2 {
				t.Fatal("valid multi-input binding did not construct both readers", err)
			}
			sort.Strings(selected)
			// Input slices remain caller-owned; changing one cannot widen or
			// rewrite either descriptor or the host's captured membership map.
			foreign := uuid.NewString()
			input.Sources[0].ID = foreign
			for _, tool := range bound {
				if len(tool.InputSchema()) > 32<<10 || !strings.Contains(tool.Description(), "offset 0 with limit 16") || !strings.Contains(tool.Description(), "next_offset") {
					t.Fatal("bounded first-page guidance was lost")
				}
				// This is the exact pinned provider sanitizer used before wire
				// serialization. Enum and descriptions must survive that boundary.
				for _, raw := range []json.RawMessage{tool.InputSchema(), spark.SanitizeSchemaForOpenAINonStrict(tool.InputSchema())} {
					var advertised struct {
						Properties struct {
							Snapshot struct {
								Enum []string `json:"enum"`
							} `json:"snapshot_id"`
							Limit struct {
								Enum        []int  `json:"enum"`
								Minimum     int    `json:"minimum"`
								Maximum     int    `json:"maximum"`
								Description string `json:"description"`
							} `json:"limit"`
						} `json:"properties"`
					}
					if json.Unmarshal(raw, &advertised) != nil || !reflect.DeepEqual(advertised.Properties.Snapshot.Enum, selected) || len(advertised.Properties.Limit.Enum) != 16 || advertised.Properties.Limit.Minimum != 1 || advertised.Properties.Limit.Maximum != 16 || !strings.Contains(advertised.Properties.Limit.Description, "Use 16") {
						t.Fatal("finite schema or provider sanitization lost exact choices")
					}
					schema, _, compileErr := roles.CompileToolSchema(raw)
					if compileErr != nil {
						t.Fatal(compileErr)
					}
					for _, id := range selected {
						for limit := 1; limit <= 16; limit++ {
							if advertised.Properties.Limit.Enum[limit-1] != limit {
								t.Fatal("a legitimate page size was removed")
							}
							value, parseErr := roles.ParseToolJSON(fixtureJSON(t, pageRequest{SnapshotID: id, Offset: 0, Limit: limit}))
							if parseErr != nil || schema.Validate(value) != nil {
								t.Fatal("an authorized snapshot/page size was narrowed away")
							}
						}
					}
					for _, args := range []map[string]any{
						{"snapshot_id": foreign, "offset": 0, "limit": 16},
						{"snapshot_id": resultID, "offset": 0, "limit": 16},
						{"snapshot_id": taskID, "offset": 0, "limit": 16},
						{"snapshot_id": constraintID, "offset": 0, "limit": 16},
						{"snapshot_id": selected[0], "offset": 0, "limit": 100},
						{"snapshot_id": selected[0], "offset": 0, "limit": 0},
						{"snapshot_id": selected[0], "offset": 0, "limit": 17},
						{"snapshot_id": selected[0], "offset": 0, "limit": "16"},
						{"snapshot_id": selected[0], "offset": 513, "limit": 16},
						{"snapshot_id": selected[0], "offset": 0, "limit": 16, "view": "inventory"},
					} {
						value, parseErr := roles.ParseToolJSON(fixtureJSON(t, args))
						if parseErr != nil || schema.Validate(value) == nil {
							t.Fatal("foreign identity, invalid limit or extra field passed finite schema")
						}
					}
				}
				if _, err := tool.Execute(context.Background(), fixtureJSON(t, pageRequest{SnapshotID: foreign, Limit: 16})); !errors.Is(err, contract.ErrPermission) {
					t.Fatal("schema binding weakened the host's independent membership gate", err)
				}
			}
		})
	}
}

func TestReconProfileGuidanceMatchesBoundReaderWire(t *testing.T) {
	profiles, err := roles.LoadProfiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, phrase := range []string{"schema enum", "`snapshot_id`, `offset` and `limit`", "`offset: 0`", "`limit: 16`", "between 1 and 16", "`next_offset`", "do not add a `view` field"} {
		if !strings.Contains(profiles["recon"].Body, phrase) {
			t.Fatal("Recon profile lost finite argument or pagination guidance", phrase)
		}
	}
}
