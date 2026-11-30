// Package recon exposes immutable selected-input facts to the read-only Recon
// role. A manifest is an inventory, never a retained execution payload.
package recon

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/url"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot/contract"
)

const MaxManifestBytes = 256 << 10

type Manifest struct {
	SchemaVersion   int         `json:"schema_version"`
	TaskID          string      `json:"task_id"`
	ConstraintsRef  string      `json:"constraints_ref"`
	ExecutionRef    string      `json:"execution_ref,omitempty"`
	ExecutionSHA256 string      `json:"execution_sha256,omitempty"`
	Recordings      []Recording `json:"recordings"`
	Operations      []Operation `json:"operations"`
	Exchanges       []Exchange  `json:"exchanges"`
	Gaps            []Gap       `json:"gaps"`
}

type Recording struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	EntryCount    int    `json:"entry_count"`
	SelectedCount int    `json:"selected_count"`
	Complete      bool   `json:"complete"`
}

type Operation struct {
	ID           string   `json:"id"`
	Origin       string   `json:"origin"`
	Method       string   `json:"method"`
	Path         string   `json:"path"`
	ExchangeRefs []string `json:"exchange_refs"`
	Usable       bool     `json:"usable"`
}

type Exchange struct {
	ID          string `json:"id"`
	RecordingID string `json:"recording_id"`
	OperationID string `json:"operation_id"`
	Sequence    int    `json:"sequence"`
	Status      int    `json:"status"`
	InScope     bool   `json:"in_scope"`
}

// Gap codes are host facts; captured text cannot become an instruction or an
// unredacted model-facing diagnostic. RecordingID is empty only for a global cap.
type Gap struct {
	RecordingID string `json:"recording_id"`
	Code        string `json:"code"`
}

func ParseManifest(raw []byte) (*Manifest, error) {
	var manifest Manifest
	if strictJSON(raw, MaxManifestBytes, &manifest) != nil || manifest.SchemaVersion != 1 || !id(manifest.TaskID) || !id(manifest.ConstraintsRef) ||
		len(manifest.Recordings) == 0 || len(manifest.Recordings) > contract.MaxReconRecordings || len(manifest.Exchanges) > contract.MaxReconExchanges || len(manifest.Operations) > 64 || len(manifest.Gaps) > 4*contract.MaxReconRecordings+1 {
		return nil, contract.ErrInvalid
	}
	if manifest.ExecutionRef != "" || manifest.ExecutionSHA256 != "" {
		digest, err := hex.DecodeString(manifest.ExecutionSHA256)
		if !id(manifest.ExecutionRef) || err != nil || len(digest) != 32 || hex.EncodeToString(digest) != manifest.ExecutionSHA256 {
			return nil, contract.ErrInvalid
		}
	}
	recordings, operations, exchanges := map[string]Recording{}, map[string]Operation{}, map[string]Exchange{}
	for _, r := range manifest.Recordings {
		if !id(r.ID) || r.Kind != "independent" && r.Kind != "scenario" && r.Kind != "unclassified" || r.EntryCount < 0 || r.SelectedCount < 0 || r.SelectedCount > contract.MaxReconExchanges || r.SelectedCount > r.EntryCount || r.Complete != (r.EntryCount == r.SelectedCount) {
			return nil, contract.ErrInvalid
		}
		if _, exists := recordings[r.ID]; exists {
			return nil, contract.ErrInvalid
		}
		recordings[r.ID] = r
	}
	for _, o := range manifest.Operations {
		if !id(o.ID) || !origin(o.Origin) || !method(o.Method) || !structural(o.Path) || len(o.ExchangeRefs) == 0 || len(o.ExchangeRefs) > contract.MaxReconExchanges {
			return nil, contract.ErrInvalid
		}
		if _, exists := operations[o.ID]; exists {
			return nil, contract.ErrInvalid
		}
		operations[o.ID] = o
	}
	counts := map[string]int{}
	sequence := map[string]bool{}
	for _, e := range manifest.Exchanges {
		if !id(e.ID) || e.Sequence < 0 || e.Status < 0 || e.Status > 999 {
			return nil, contract.ErrInvalid
		}
		if _, exists := recordings[e.RecordingID]; !exists {
			return nil, contract.ErrInvalid
		}
		if _, exists := operations[e.OperationID]; !exists {
			return nil, contract.ErrInvalid
		}
		if _, exists := exchanges[e.ID]; exists {
			return nil, contract.ErrInvalid
		}
		key := e.RecordingID + "/" + jsonNumber(e.Sequence)
		if sequence[key] {
			return nil, contract.ErrInvalid
		}
		sequence[key] = true
		exchanges[e.ID] = e
		counts[e.RecordingID]++
	}
	for _, r := range manifest.Recordings {
		if counts[r.ID] != r.SelectedCount {
			return nil, contract.ErrInvalid
		}
	}
	for _, o := range manifest.Operations {
		seen := map[string]bool{}
		usable := false
		for _, ref := range o.ExchangeRefs {
			e, exists := exchanges[ref]
			if !exists || seen[ref] || e.OperationID != o.ID {
				return nil, contract.ErrInvalid
			}
			seen[ref] = true
			r := recordings[e.RecordingID]
			usable = usable || e.InScope && (r.Kind == "independent" || r.Kind == "scenario" && r.Complete)
		}
		for _, e := range manifest.Exchanges {
			if e.OperationID == o.ID && !seen[e.ID] {
				return nil, contract.ErrInvalid
			}
		}
		if usable != o.Usable {
			return nil, contract.ErrInvalid
		}
	}
	seenGaps := map[Gap]bool{}
	for _, gap := range manifest.Gaps {
		_, owned := recordings[gap.RecordingID]
		if seenGaps[gap] || gap.Code != "inventory_limit" && gap.Code != "metadata_unavailable" && gap.Code != "unclassified_recording" && gap.Code != "incomplete_recording" && gap.Code != "outside_scope" || gap.RecordingID != "" && !owned || gap.RecordingID == "" && gap.Code != "inventory_limit" {
			return nil, contract.ErrInvalid
		}
		seenGaps[gap] = true
	}
	return &manifest, nil
}

func id(value string) bool {
	u, err := uuid.Parse(value)
	return err == nil && u.String() == value
}

func jsonNumber(value int) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func method(value string) bool {
	if value == "" || len(value) > 32 {
		return false
	}
	for _, c := range value {
		if c < 'A' || c > 'Z' {
			return false
		}
	}
	return true
}

func origin(value string) bool {
	u, err := url.Parse(value)
	return err == nil && len(value) <= 4096 && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil && u.Opaque == "" && u.Path == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func structural(value string) bool {
	if value == "/" {
		return true
	}
	if len(value) > 64*10 || !strings.HasPrefix(value, "/") {
		return false
	}
	for _, segment := range strings.Split(value[1:], "/") {
		if segment != "[segment]" {
			return false
		}
	}
	return true
}

// strictJSON rejects unknown, missing, duplicate and null fields recursively.
// It is also used for tool arguments, where schema validation is not authority.
func strictJSON(raw []byte, limit int, target any) error {
	if len(raw) == 0 || len(raw) > limit || !utf8.Valid(raw) {
		return contract.ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	nodes := 0
	var visit func(int) error
	visit = func(depth int) error {
		nodes++
		if depth > 32 || nodes > 32768 {
			return contract.ErrInvalid
		}
		token, err := d.Token()
		if err != nil || token == nil {
			return contract.ErrInvalid
		}
		switch token {
		case json.Delim('{'):
			seen := map[string]bool{}
			for d.More() {
				key, err := d.Token()
				name, ok := key.(string)
				if err != nil || !ok || seen[name] {
					return contract.ErrInvalid
				}
				seen[name] = true
				if err := visit(depth + 1); err != nil {
					return err
				}
			}
			if end, err := d.Token(); err != nil || end != json.Delim('}') {
				return contract.ErrInvalid
			}
		case json.Delim('['):
			for d.More() {
				if err := visit(depth + 1); err != nil {
					return err
				}
			}
			if end, err := d.Token(); err != nil || end != json.Delim(']') {
				return contract.ErrInvalid
			}
		}
		return nil
	}
	if visit(0) != nil {
		return contract.ErrInvalid
	}
	if _, err := d.Token(); err != io.EOF {
		return contract.ErrInvalid
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(target) != nil || required(raw, reflect.TypeOf(target).Elem()) != nil {
		return contract.ErrInvalid
	}
	return nil
}

func required(raw []byte, kind reflect.Type) error {
	switch kind.Kind() {
	case reflect.Struct:
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || fields == nil {
			return contract.ErrInvalid
		}
		for i := range kind.NumField() {
			field := kind.Field(i)
			tag := strings.Split(field.Tag.Get("json"), ",")
			value, exists := fields[tag[0]]
			if !exists && len(tag) > 1 && tag[1] == "omitempty" {
				continue
			}
			if !exists || required(value, field.Type) != nil {
				return contract.ErrInvalid
			}
		}
	case reflect.Slice:
		var values []json.RawMessage
		if json.Unmarshal(raw, &values) != nil || values == nil {
			return contract.ErrInvalid
		}
		for _, value := range values {
			if required(value, kind.Elem()) != nil {
				return contract.ErrInvalid
			}
		}
	}
	return nil
}
