package mutate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ffuuzz/internal/model"
)

const (
	LLMPromptVersion    = "json-string-values-v1"
	MaxLLMTargets       = 32
	MaxLLMPayloads      = 32
	MaxLLMValueBytes    = 512
	MaxLLMResponseBytes = 32 << 10
	maxLLMContextBody   = 64 << 10
)

// The consumer owns this interface; triage providers need not implement it.
type PayloadGenerator interface {
	GeneratePayloads(context.Context, LLMPayloadRequest) (LLMPayloadBatch, error)
}

// Targets expose finite local classifications, never HTTP values or field names.
type LLMPayloadTarget struct {
	ID           string `json:"id"`
	Semantic     string `json:"semantic"`
	LengthBucket string `json:"length_bucket"`
}

type LLMPayloadRequest struct {
	Version     string             `json:"version"`
	MaxPayloads int                `json:"max_payloads"`
	Targets     []LLMPayloadTarget `json:"targets"`
}

type LLMPayload struct {
	TargetID string `json:"target_id"`
	Value    string `json:"value"`
}

type LLMPayloadBatch struct {
	Model    string
	Payloads []LLMPayload
}

// Zero budgets select bounded defaults; disabled options cannot hide settings.
func ResolveLLMMutationConfig(cfg model.LLMMutationConfig) (model.LLMMutationConfig, error) {
	if !cfg.Enabled {
		if cfg.MaxTargets != 0 || cfg.MaxPayloads != 0 || cfg.TimeoutSec != 0 {
			return cfg, errors.New("LLM mutation limits require enabled")
		}
		return cfg, nil
	}
	if cfg.MaxTargets < 0 || cfg.MaxTargets > MaxLLMTargets || cfg.MaxPayloads < 0 || cfg.MaxPayloads > MaxLLMPayloads || cfg.TimeoutSec < 0 || cfg.TimeoutSec > 300 {
		return cfg, errors.New("LLM mutation limits: targets/payloads 1–32, timeout 1–300 seconds, or 0 for defaults")
	}
	if cfg.MaxTargets == 0 {
		cfg.MaxTargets = 8
	}
	if cfg.MaxPayloads == 0 {
		cfg.MaxPayloads = 16
	}
	if cfg.TimeoutSec == 0 {
		cfg.TimeoutSec = 120
	}
	return cfg, nil
}

type llmTarget struct {
	public  LLMPayloadTarget
	key     string
	pointer string
	old     string
	bodyLen int
}

// A builder retains only a bounded private target map while the corpus streams.
type LLMPlanBuilder struct {
	cfg     model.LLMMutationConfig
	maxBody int
	targets []llmTarget
	seen    map[string]bool
}

func NewLLMPlanBuilder(cfg model.LLMMutationConfig, maxBody int) (*LLMPlanBuilder, error) {
	resolved, err := ResolveLLMMutationConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &LLMPlanBuilder{cfg: resolved, maxBody: min(bodyBudget(maxBody), maxLLMContextBody), seen: make(map[string]bool)}, nil
}

// Observe is called before workers start, in stable corpus order.
func (b *LLMPlanBuilder) Observe(session model.RecordingSession) {
	if !b.cfg.Enabled {
		return
	}
	for _, ex := range session.Entries {
		if len(b.targets) >= b.cfg.MaxTargets {
			return
		}
		if !isJSONType(contentType(ex)) || ex.Request.HTTP1Framing != "" {
			continue
		}
		body, ok := decodedBody(ex, b.maxBody)
		if !ok || !utf8.Valid(body) || !json.Valid(body) {
			continue
		}
		parser := jsonSpanParser{body: body}
		if _, err := parser.parse("", 0); err != nil {
			continue
		}
		key := llmRequestKey(ex)
		for _, node := range parser.nodes {
			value, ok := node.value.(string)
			if !ok || len(node.pointer) > 1024 {
				continue
			}
			identity := key + "\x00" + node.pointer
			if b.seen[identity] {
				continue
			}
			b.seen[identity] = true
			b.targets = append(b.targets, llmTarget{key: key, pointer: node.pointer, old: string(body[node.start:node.end]), bodyLen: len(body), public: LLMPayloadTarget{
				ID: fmt.Sprintf("t%d", len(b.targets)+1), Semantic: llmSemantic(node.pointer), LengthBucket: llmLengthBucket(len(value)),
			}})
			if len(b.targets) >= b.cfg.MaxTargets {
				return
			}
		}
	}
}

func (b *LLMPlanBuilder) Request() LLMPayloadRequest {
	req := LLMPayloadRequest{Version: LLMPromptVersion, MaxPayloads: b.cfg.MaxPayloads}
	for _, target := range b.targets {
		req.Targets = append(req.Targets, target.public)
	}
	return req
}

func (b *LLMPlanBuilder) PreparationTimeout() time.Duration {
	return time.Duration(b.cfg.TimeoutSec) * time.Second
}

// Prepare makes exactly one request. The resulting cache is immutable in replay.
func (b *LLMPlanBuilder) Prepare(ctx context.Context, generator PayloadGenerator) (*LLMMutator, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !b.cfg.Enabled {
		return nil, nil
	}
	if generator == nil {
		return nil, errors.New("LLM mutation provider is unavailable")
	}
	if len(b.targets) == 0 {
		return nil, errors.New("LLM mutation has no supported JSON string targets")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(b.cfg.TimeoutSec)*time.Second)
	defer cancel()
	batch, err := generator.GeneratePayloads(ctx, b.Request())
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err != nil {
		var failure *model.LLMError
		if errors.As(err, &failure) {
			return nil, &model.LLMError{Code: failure.Code}
		}
		return nil, errors.New("LLM mutation preparation failed")
	}
	return b.freeze(batch)
}

type llmEdit struct {
	target llmTarget
	value  string
}

// LLMMutator applies validated, cached values. It has no network dependencies.
type LLMMutator struct {
	stored     json.RawMessage
	edits      map[string][]llmEdit
	provenance model.LLMMutationProvenance
	maxBody    int
}

func (b *LLMPlanBuilder) freeze(batch LLMPayloadBatch) (*LLMMutator, error) {
	if batch.Model == "" || len(batch.Model) > 256 || !utf8.ValidString(batch.Model) || strings.IndexFunc(batch.Model, unicode.IsControl) >= 0 {
		return nil, errors.New("invalid LLM mutation model identity")
	}
	if err := ValidateLLMPayloads(b.Request(), batch.Payloads); err != nil {
		return nil, err
	}
	byID := make(map[string]llmTarget, len(b.targets))
	for _, target := range b.targets {
		byID[target.public.ID] = target
	}
	m := &LLMMutator{edits: make(map[string][]llmEdit), maxBody: b.maxBody}
	for _, payload := range batch.Payloads {
		target := byID[payload.TargetID]
		replacement, _ := json.Marshal(payload.Value)
		if bytes.Equal([]byte(target.old), replacement) || target.bodyLen-len(target.old)+len(replacement) > b.maxBody {
			continue
		}
		m.edits[target.key] = append(m.edits[target.key], llmEdit{target: target, value: string(replacement)})
	}
	if len(m.edits) == 0 {
		return nil, errors.New("LLM mutation plan contains no effective values")
	}
	// Include the private request binding in the digest without disclosing it.
	frozen, _ := json.Marshal(struct {
		Version  string
		Model    string
		Targets  []llmTargetDigest
		Payloads []LLMPayload
	}{
		LLMPromptVersion, batch.Model, b.targetDigests(), batch.Payloads,
	})
	digest := sha256.Sum256(frozen)
	m.provenance = model.LLMMutationProvenance{Version: 1, Model: batch.Model, PromptVersion: LLMPromptVersion, PlanSHA256: hex.EncodeToString(digest[:])}
	m.stored, _ = json.Marshal(savedLLMPlan{Version: 1, Prompt: LLMPromptVersion, Targets: b.targetDigests(), Batch: batch, SHA256: m.provenance.PlanSHA256})
	return m, nil
}

type llmTargetDigest struct{ ID, Request, Pointer string }

func (b *LLMPlanBuilder) targetDigests() []llmTargetDigest {
	out := make([]llmTargetDigest, 0, len(b.targets))
	for _, target := range b.targets {
		out = append(out, llmTargetDigest{target.public.ID, target.key, target.pointer})
	}
	return out
}

// Validate the request too, so callers cannot inject arbitrary text via metadata.
func ValidateLLMPayloadRequest(req LLMPayloadRequest) error {
	if req.Version != LLMPromptVersion || len(req.Targets) == 0 || len(req.Targets) > MaxLLMTargets || req.MaxPayloads < 1 || req.MaxPayloads > MaxLLMPayloads {
		return errors.New("invalid LLM mutation request limits")
	}
	seen := make(map[string]bool)
	for i, target := range req.Targets {
		if target.ID != fmt.Sprintf("t%d", i+1) || seen[target.ID] {
			return errors.New("invalid LLM mutation target ID")
		}
		seen[target.ID] = true
		switch target.Semantic {
		case "text", "email", "identifier", "search", "url", "credential", "name":
		default:
			return errors.New("invalid LLM mutation semantic")
		}
		switch target.LengthBucket {
		case "empty", "short", "medium", "long":
		default:
			return errors.New("invalid LLM mutation length bucket")
		}
	}
	return nil
}

func ValidateLLMPayloads(req LLMPayloadRequest, payloads []LLMPayload) error {
	if err := ValidateLLMPayloadRequest(req); err != nil {
		return err
	}
	if len(payloads) == 0 || len(payloads) > req.MaxPayloads {
		return errors.New("invalid LLM payload count")
	}
	allowed := make(map[string]bool, len(req.Targets))
	for _, target := range req.Targets {
		allowed[target.ID] = true
	}
	seen := make(map[LLMPayload]bool, len(payloads))
	for _, payload := range payloads {
		if !allowed[payload.TargetID] || len(payload.Value) > MaxLLMValueBytes || !utf8.ValidString(payload.Value) || seen[payload] {
			return errors.New("invalid or duplicate LLM payload")
		}
		if !llmPayloadNetworkSafe(payload.Value) {
			return errors.New("LLM payload contains an unsupported network destination")
		}
		seen[payload] = true
	}
	return nil
}

func (m *LLMMutator) Mutate(ex model.Exchange, rng *rand.Rand, intensity float64) MutationResult {
	if rng == nil || intensity <= 0 || math.IsNaN(intensity) {
		return mutationOutcome(ex, MutationSkipped, "disabled_or_missing_rng")
	}
	edits := m.edits[llmRequestKey(ex)]
	if len(edits) == 0 {
		return mutationOutcome(ex, MutationSkipped, "no_llm_plan_for_request")
	}
	body, ok := decodedBody(ex, m.maxBody)
	if !ok || !isJSONType(contentType(ex)) || ex.Request.HTTP1Framing != "" {
		return mutationOutcome(ex, MutationSkipped, "unsupported_llm_input")
	}
	parser := jsonSpanParser{body: body}
	if _, err := parser.parse("", 0); err != nil {
		return mutationOutcome(ex, MutationSkipped, "invalid_llm_json_input")
	}
	edit := edits[rng.Intn(len(edits))]
	for _, node := range parser.nodes {
		if node.pointer != edit.target.pointer || string(body[node.start:node.end]) != edit.target.old {
			continue
		}
		if len(body)-(node.end-node.start)+len(edit.value) > m.maxBody {
			return mutationOutcome(ex, MutationSkipped, "body_budget_exceeded")
		}
		out := make([]byte, 0, len(body)-(node.end-node.start)+len(edit.value))
		out = append(out, body[:node.start]...)
		out = append(out, edit.value...)
		out = append(out, body[node.end:]...)
		after := cloneExchange(ex)
		after.Request.BodyB64 = base64.StdEncoding.EncodeToString(out)
		deleteHeader(after.Request.Headers, "Content-Length")
		// Unchanged URL/header values are checked against campaign limits by Pipeline.
		maxHeader := headerBudget(0)
		for _, values := range ex.Request.Headers {
			for _, value := range values {
				maxHeader = max(maxHeader, len(value))
			}
		}
		result := finishMutation(ex, after, "llm", "json_string", "semantic", max(urlBudget(0), uriTargetLength(ex)), maxHeader, m.maxBody)
		for i := range result.Changes {
			provenance := m.provenance
			provenance.TargetID = edit.target.public.ID
			result.Changes[i].LLM = &provenance
			if result.Changes[i].Locator == "/request/body_b64" {
				result.Changes[i].JSONPointer = node.pointer
			}
		}
		return result
	}
	return mutationOutcome(ex, MutationSkipped, "llm_target_not_found")
}

func llmRequestKey(ex model.Exchange) string {
	// Length-framed JSON avoids ambiguous concatenation of request components.
	parts := []string{ex.Request.Method, ex.Request.Path, ex.Request.Query, ex.Request.BodyB64}
	// Preserve old plan identities while separating explicit empty-query inputs.
	if ex.Request.ForceQuery {
		parts = append(parts, "force_query")
	}
	data, _ := json.Marshal(parts)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func llmLengthBucket(n int) string {
	switch {
	case n == 0:
		return "empty"
	case n <= 32:
		return "short"
	case n <= 256:
		return "medium"
	default:
		return "long"
	}
}

func llmSemantic(pointer string) string {
	parts := strings.Split(pointer, "/")
	name := strings.ToLower(parts[len(parts)-1])
	switch {
	case strings.Contains(name, "password"), strings.Contains(name, "secret"), strings.Contains(name, "token"):
		return "credential"
	case strings.Contains(name, "email"):
		return "email"
	case name == "id", strings.HasSuffix(name, "_id"), strings.Contains(name, "uuid"):
		return "identifier"
	case name == "q", strings.Contains(name, "search"), strings.Contains(name, "query"):
		return "search"
	case strings.Contains(name, "url"), strings.Contains(name, "uri"):
		return "url"
	case strings.Contains(name, "name"):
		return "name"
	default:
		return "text"
	}
}
