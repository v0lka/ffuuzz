package operations

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"ffuuzz/internal/model"
)

const (
	maxPreparedArtifactDepth  = 32
	maxPreparedArtifactNodes  = 32768
	maxPreparedSessionEntries = 1024
	maxPreparedTotalEntries   = 4096
)

func invalidPreparedArtifactInput() error {
	return Fail("INVALID_ARTIFACT_INPUT", "artifact input is invalid or exceeds preparation limits", KindUnprocessable)
}

// validatePreparedArtifact interprets only already verified local bytes. It
// checks bounded structure without normalizing probes or authorizing execution.
func validatePreparedArtifact(ctx context.Context, data []byte, expected ArtifactVerification, findingType model.FindingType) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(data) == 0 || int64(len(data)) > maxArtifactVerificationBytes || !utf8.Valid(data) {
		return invalidPreparedArtifactInput()
	}
	walk := preparedJSONWalk{ctx: ctx, decoder: json.NewDecoder(bytes.NewReader(data)), root: make(map[string]bool)}
	walk.decoder.UseNumber()
	if _, err := walk.value(1); err != nil {
		return preparedValidationError(ctx)
	}
	for _, key := range []string{"schema_version", "finding_id", "campaign_id", "run_id", "target", "failure_criterion", "session", "mutation_seed", "matched_exchange_index"} {
		if !walk.root[key] {
			return preparedValidationError(ctx)
		}
	}
	if _, err := walk.decoder.Token(); err != io.EOF {
		return preparedValidationError(ctx)
	}
	// Avoid ArtifactPayload.UnmarshalJSON's legacy compatibility behavior while
	// retaining the decimal-string int64 seed and all published typed fields.
	type preparedPayload model.ArtifactPayload
	var payload preparedPayload
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&payload) != nil {
		return preparedValidationError(ctx)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if payload.SchemaVersion != model.ArtifactSchemaVersion || payload.SchemaVersion != expected.SchemaVersion || payload.FindingID != expected.FindingID || payload.CampaignID != expected.CampaignID || payload.RunID != expected.ArtifactRunID || findingType == "" || payload.FailureCriterion.Type != findingType || !preparedBaseURL(payload.Target.BaseURL) {
		return invalidPreparedArtifactInput()
	}
	if payload.FailureCriterion.TimeoutMs != 0 {
		if _, err := model.RequestTimeout(payload.FailureCriterion.TimeoutMs); err != nil {
			return invalidPreparedArtifactInput()
		}
	}
	total := 0
	if err := validatePreparedSession(ctx, &payload.Session, &total); err != nil {
		return err
	}
	if payload.MatchedExchangeIndex == nil || !preparedIndex(*payload.MatchedExchangeIndex, len(payload.Session.Entries)) {
		return invalidPreparedArtifactInput()
	}
	for _, session := range []*model.RecordingSession{payload.TimeoutControlSession, payload.ServerErrorControlSession, payload.FormalControlSession} {
		if session != nil {
			if err := validatePreparedSession(ctx, session, &total); err != nil {
				return err
			}
		}
	}
	var control *model.RecordingSession
	switch findingType {
	case model.FindingTimeout:
		control = payload.TimeoutControlSession
	case model.FindingServerError:
		control = payload.ServerErrorControlSession
	default:
		control = payload.FormalControlSession
	}
	if control != nil && payload.SequenceCriterion == nil && !preparedIndex(*payload.MatchedExchangeIndex, len(control.Entries)) {
		return invalidPreparedArtifactInput()
	}
	if payload.SequenceCriterion != nil && !preparedSequence(payload.SequenceCriterion, control, len(payload.Session.Entries), *payload.MatchedExchangeIndex) {
		return invalidPreparedArtifactInput()
	}
	ruleSets := [][]model.ExtractionRule{payload.TimeoutExtractionRules, payload.ServerErrorExtractionRules, payload.FormalExtractionRules}
	if payload.ML != nil {
		if err := validatePreparedSession(ctx, &payload.ML.Control, &total); err != nil {
			return err
		}
		if !preparedIndex(payload.ML.ControlIndex, len(payload.ML.Control.Entries)) {
			return invalidPreparedArtifactInput()
		}
		ruleSets = append(ruleSets, payload.ML.Rules)
	}
	if original := payload.Minimization; original != nil {
		// Published reductions retain both originals unless omission is explicit.
		for _, session := range []*model.RecordingSession{&original.OriginalSession, &original.OriginalControlSession} {
			if !original.OriginalsOmitted || preparedSessionSupplied(session) {
				if err := validatePreparedSession(ctx, session, &total); err != nil {
					return err
				}
			}
		}
		if len(original.OriginalSession.Entries) != 0 && !preparedIndex(original.OriginalMatchedExchangeIndex, len(original.OriginalSession.Entries)) {
			return invalidPreparedArtifactInput()
		}
		if original.OriginalSequenceCriterion == nil && (len(original.OriginalSession.Entries) != 0 || len(original.OriginalControlSession.Entries) != 0) && !preparedIndex(original.OriginalMatchedExchangeIndex, len(original.OriginalControlSession.Entries)) {
			return invalidPreparedArtifactInput()
		}
		if original.OriginalSequenceCriterion != nil && !preparedSequence(original.OriginalSequenceCriterion, &original.OriginalControlSession, len(original.OriginalSession.Entries), original.OriginalMatchedExchangeIndex) {
			return invalidPreparedArtifactInput()
		}
	}
	for _, rules := range ruleSets {
		if err := ctx.Err(); err != nil {
			return err
		}
		if model.ValidateExtractionRules(rules) != nil {
			return invalidPreparedArtifactInput()
		}
	}
	return ctx.Err()
}

func preparedValidationError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return invalidPreparedArtifactInput()
}

func preparedBaseURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	validScheme := strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")
	if !validScheme || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") || u.Opaque != "" || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		value, err := strconv.ParseUint(port, 10, 16)
		if err != nil || value == 0 {
			return false
		}
	}
	return true
}

func preparedIndex(index, length int) bool { return index >= 0 && index < length }

func preparedSessionSupplied(session *model.RecordingSession) bool {
	return session.SchemaVersion != 0 || session.ID != "" || session.Kind != "" || session.Source != "" || !session.CreatedAt.IsZero() || session.Target != (model.TargetInfo{}) || session.Entries != nil || session.EntryCount != 0
}

func preparedSequence(sequence *model.SequenceCriterion, control *model.RecordingSession, candidateLength, matchedIndex int) bool {
	if control == nil || !preparedIndex(sequence.ControlIndex, len(control.Entries)) || !preparedIndex(sequence.Consumer, len(control.Entries)) || len(sequence.Order) != candidateLength || !preparedIndex(matchedIndex, len(sequence.Order)) || sequence.Order[matchedIndex] != sequence.ControlIndex {
		return false
	}
	// Preserve the published no-single-producer form with its exact scalar
	// transition links. This does not validate the state machine or HTTP prefix.
	if sequence.Operator == "state_explore" {
		transition := sequence.StateTransition
		if sequence.Producer != -1 || transition == nil || transition.Version != 1 || transition.From == "" || transition.Action != sequence.Consumer || sequence.ControlIndex != sequence.Consumer || matchedIndex != candidateLength-1 {
			return false
		}
	} else if !preparedIndex(sequence.Producer, len(control.Entries)) {
		return false
	}
	for _, index := range sequence.Order {
		if !preparedIndex(index, len(control.Entries)) {
			return false
		}
	}
	return true
}

func validatePreparedSession(ctx context.Context, session *model.RecordingSession, total *int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	length := len(session.Entries)
	if length < 1 || length > maxPreparedSessionEntries || length > maxPreparedTotalEntries-*total || session.EntryCount < 0 || session.EntryCount > 0 && session.EntryCount != length || session.Kind != "" && !session.Kind.Valid() {
		return invalidPreparedArtifactInput()
	}
	switch session.Source {
	case "", "legacy", "proxy", "har", "openapi", "crawl", "json":
	default:
		return invalidPreparedArtifactInput()
	}
	*total += length
	for _, entry := range session.Entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !preparedMethod(entry.Request.Method) || entry.Request.Path == "" || entry.Request.BodyTruncated {
			return invalidPreparedArtifactInput()
		}
		for _, body := range []string{entry.Request.BodyB64, entry.Response.BodyB64} {
			if _, err := io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding, strings.NewReader(body))); err != nil {
				return invalidPreparedArtifactInput()
			}
		}
	}
	return ctx.Err()
}

func preparedMethod(method string) bool {
	if method == "" {
		return false
	}
	for _, c := range method {
		valid := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", c)
		if !valid {
			return false
		}
	}
	return true
}

// A token pass bounds allocation before typed decoding and rejects ambiguous
// object members, including escaped keys and Unicode case-fold equivalents.
type preparedJSONWalk struct {
	ctx     context.Context
	decoder *json.Decoder
	nodes   int
	root    map[string]bool
}

func (w *preparedJSONWalk) value(depth int) (bool, error) {
	if err := w.ctx.Err(); err != nil {
		return false, err
	}
	w.nodes++
	if depth > maxPreparedArtifactDepth || w.nodes > maxPreparedArtifactNodes {
		return false, invalidPreparedArtifactInput()
	}
	token, err := w.decoder.Token()
	if err != nil {
		return false, err
	}
	delimiter, container := token.(json.Delim)
	if !container {
		return token != nil, nil
	}
	if delimiter != '{' && delimiter != '[' {
		return false, invalidPreparedArtifactInput()
	}
	seen := make(map[string]bool)
	for w.decoder.More() {
		key := ""
		if delimiter == '{' {
			member, err := w.decoder.Token()
			if err != nil {
				return false, err
			}
			var ok bool
			key, ok = member.(string)
			if !ok || seen[preparedFoldKey(key)] {
				return false, invalidPreparedArtifactInput()
			}
			seen[preparedFoldKey(key)] = true
			w.nodes++
		}
		nonnull, err := w.value(depth + 1)
		if err != nil {
			return false, err
		}
		if depth == 1 && delimiter == '{' {
			w.root[key] = nonnull
		}
	}
	end, err := w.decoder.Token()
	if err != nil || delimiter == '{' && end != json.Delim('}') || delimiter == '[' && end != json.Delim(']') {
		return false, invalidPreparedArtifactInput()
	}
	return true, nil
}

func preparedFoldKey(key string) string {
	return strings.Map(func(r rune) rune {
		folded := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < folded {
				folded = next
			}
		}
		return folded
	}, key)
}
