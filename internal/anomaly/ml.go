package anomaly

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"mime"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
)

type MLBaseline struct {
	Isolation model.MLScore
	Embedding model.MLScore
	forest    *ml.IsolationForest
	centroid  []float64
}

func IsMLType(t model.FindingType) bool {
	return t == model.FindingIsolationForest || t == model.FindingEmbedding
}
func mlScore(detector, version, scope string, seed int64, at time.Time, age time.Duration) model.MLScore {
	return model.MLScore{
		Detector:             detector,
		State:                "disabled",
		AlgorithmVersion:     version,
		FeatureSchemaVersion: 1,
		Seed:                 seed,
		ScopeSHA256:          scope,
		MeasuredAt:           at,
		ExpiresAt:            at.Add(age),
		Limitations:          []string{"advisory_only", "real_labeled_quality_unverified"},
	}
}

// Only complete healthy control observations can fit either baseline model.
func FitMLBaseline(ctx context.Context, controls []model.ExchangeResult, c model.MLConfig, scope string, at time.Time, age time.Duration, p ml.EmbeddingProvider) *MLBaseline {
	c, err := model.ResolveMLConfig(c)
	if err != nil {
		return nil
	}

	b := &MLBaseline{Isolation: mlScore("isolation_forest", ml.IsolationForestVersion, scope, *c.IsolationForest.Seed, at, age), Embedding: mlScore("embeddings", ml.EmbeddingVersion, scope, 0, at, age)}

	if c.IsolationForest.Enabled {
		b.Isolation.State = "insufficient_data"
		b.Isolation.ReasonCode = "INSUFFICIENT_CONTROLS"
		b.Isolation.Threshold = c.IsolationForest.Threshold
	}

	if c.Embeddings.Enabled {
		b.Embedding.State = "insufficient_data"
		b.Embedding.ReasonCode = "INSUFFICIENT_CONTROLS"
		b.Embedding.Threshold = c.Embeddings.Threshold
	}

	for _, r := range controls {
		if !CompleteResponse(r) || r.DurationMs < 0 || r.StatusCode < 200 || r.StatusCode >= 400 {
			state := "unavailable"
			if r.BodyTruncated {
				state = "truncated"
			}

			if c.IsolationForest.Enabled {
				b.Isolation.State = state
				b.Isolation.ReasonCode = "UNHEALTHY_CONTROL"
			}

			if c.Embeddings.Enabled {
				b.Embedding.State = state
				b.Embedding.ReasonCode = "UNHEALTHY_CONTROL"
			}

			return b
		}
	}

	// Numeric training has a fixed feature schema and no response strings.
	if c.IsolationForest.Enabled && len(controls) >= c.IsolationForest.TrainingSamples {
		values := make([][]float64, c.IsolationForest.TrainingSamples)
		for i := range values {
			values[i] = MLFeatures(controls[i])
		}

		hash, _ := json.Marshal(values)
		h := sha256.Sum256(hash)
		b.Isolation.InputSHA256 = hex.EncodeToString(h[:])
		b.Isolation.Samples = len(values)

		f, e := ml.FitIsolationForest(ctx, values, *c.IsolationForest.Seed)

		if e != nil {
			b.Isolation.State = "unavailable"
			b.Isolation.ReasonCode = "IFOREST_FIT_UNAVAILABLE"
			if errors.Is(e, ml.ErrDegenerateSamples) {
				b.Isolation.State = "degenerate"
				b.Isolation.ReasonCode = "CONSTANT_FEATURES"
			}
		} else {
			// Calibrate against the upper training tail; this is not confidence.
			scores := make([]float64, len(values))
			for i, v := range values {
				scores[i], _ = f.Score(v)
			}
			sort.Float64s(scores)

			b.Isolation.Threshold = math.Max(c.IsolationForest.Threshold, scores[(95*len(scores)+99)/100-1]+.02)

			b.Isolation.State = "ready"
			b.Isolation.ReasonCode = ""
			b.forest = f
		}
	}

	if c.Embeddings.Enabled {
		if p == nil {
			b.Embedding.State = "unavailable"
			b.Embedding.ReasonCode = "EMBEDDING_PROVIDER_UNAVAILABLE"
			return b
		}

		if len(controls) < 3 {
			return b
		}

		texts := make([]string, 0, min(len(controls), ml.MaxEmbeddingBatch))

		for _, r := range controls[:min(len(controls), ml.MaxEmbeddingBatch)] {
			text, state, code := MLEmbeddingText(r)
			if state != "ready" {
				b.Embedding.State = state
				b.Embedding.ReasonCode = code
				return b
			}
			texts = append(texts, text)
		}

		id, e := p.Identity(ctx)
		if e != nil {
			setEmbeddingError(&b.Embedding, e)
			return b
		}

		b.Embedding.Model = id.Model
		b.Embedding.ModelDigest = id.Digest
		b.Embedding.Dimension = id.Dimension

		hasher := sha256.New()
		for _, s := range texts {
			h := sha256.Sum256([]byte(s))
			_, _ = hasher.Write(h[:])
		}
		b.Embedding.InputSHA256 = hex.EncodeToString(hasher.Sum(nil))
		b.Embedding.Samples = len(texts)

		vectors, e := p.Embed(ctx, texts)
		if e != nil {
			setEmbeddingError(&b.Embedding, e)
			return b
		}

		if len(vectors) != len(texts) {
			setEmbeddingError(&b.Embedding, &ml.ProviderError{Code: "EMBEDDING_RESPONSE_INVALID"})
			return b
		}

		center, radius, e := ml.FitEmbeddingCentroid(vectors, id.Dimension)
		if e != nil {
			b.Embedding.State = "degenerate"
			b.Embedding.ReasonCode = "EMBEDDING_BASELINE_INVALID"
			return b
		}

		b.centroid = center
		b.Embedding.Threshold = math.Max(c.Embeddings.Threshold, radius+.1)
		b.Embedding.State = "ready"
		b.Embedding.ReasonCode = ""
	}

	return b
}

// Candidate scoring never fits or refreshes a model from mutated observations.
func (b *MLBaseline) Score(ctx context.Context, r model.ExchangeResult, p ml.EmbeddingProvider) (model.MLScore, model.MLScore) {
	i, e := b.Isolation, b.Embedding

	for _, s := range []*model.MLScore{&i, &e} {
		if s.State == "ready" && !time.Now().Before(s.ExpiresAt) {
			s.State = "expired"
			s.ReasonCode = "BASELINE_EXPIRED"
		}
	}

	if i.State == "ready" {
		if !CompleteResponse(r) || r.DurationMs < 0 {
			i.State = "unavailable"
			i.ReasonCode = "INCOMPLETE_RESPONSE"
			if r.BodyTruncated {
				i.State = "truncated"
			}
		} else {
			score, err := b.forest.Score(MLFeatures(r))
			if err != nil {
				i.State = "unavailable"
				i.ReasonCode = "INVALID_FEATURES"
			} else {
				i.Score = &score
			}
		}
	}

	if e.State == "ready" {
		text, state, code := MLEmbeddingText(r)
		if state != "ready" {
			e.State = state
			e.ReasonCode = code
		} else if p == nil {
			setEmbeddingError(&e, &ml.ProviderError{Code: "EMBEDDING_PROVIDER_UNAVAILABLE"})
		} else {
			id, err := p.Identity(ctx)

			if err != nil {
				setEmbeddingError(&e, err)
			} else if id.Model != e.Model || id.Digest != e.ModelDigest || id.Dimension != e.Dimension {
				setEmbeddingError(&e, &ml.ProviderError{Code: "EMBEDDING_MODEL_MISMATCH"})
			} else {
				vectors, err := p.Embed(ctx, []string{text})
				if err != nil {
					setEmbeddingError(&e, err)
				} else if len(vectors) != 1 {
					setEmbeddingError(&e, &ml.ProviderError{Code: "EMBEDDING_RESPONSE_INVALID"})
				} else {
					score, err := ml.EmbeddingDistance(vectors[0], b.centroid)
					if err != nil {
						setEmbeddingError(&e, &ml.ProviderError{Code: "EMBEDDING_VECTOR_INVALID"})
					} else {
						e.Score = &score
					}
				}
			}
		}
	}

	for _, s := range []*model.MLScore{&i, &e} {
		if s.State == "ready" {
			if ctx.Err() != nil {
				s.State = "unavailable"
				s.ReasonCode = "ML_TIMEOUT"
				s.Score = nil
			} else if !time.Now().Before(s.ExpiresAt) {
				s.State = "expired"
				s.ReasonCode = "BASELINE_EXPIRED"
				s.Score = nil
			}
		}
	}

	return i, e
}
func setEmbeddingError(s *model.MLScore, err error) {
	s.State = "unavailable"
	s.Score = nil
	s.ReasonCode = "EMBEDDING_PROVIDER_UNAVAILABLE"

	var e *ml.ProviderError
	if errors.As(err, &e) {
		s.ReasonCode = e.Code
	}

	if errors.Is(err, context.DeadlineExceeded) {
		s.ReasonCode = "EMBEDDING_TIMEOUT"
	}
}

// Version 1 uses log numeric magnitudes plus status class and MIME one-hot flags.
func MLFeatures(r model.ExchangeResult) []float64 {
	v := make([]float64, 16)
	v[0] = math.Log1p(float64(r.DurationMs))
	v[1] = math.Log1p(float64(len(r.RespBody)))
	v[2] = math.Log1p(float64(len(r.RespHeaders)))
	v[3] = float64(r.StatusCode) / 599

	if class := r.StatusCode / 100; class >= 1 && class <= 5 {
		v[3+class] = 1
	}

	t := mlMIME(r.RespHeaders)
	index := 6

	switch {
	case t == "application/json" || strings.HasSuffix(t, "+json"):
		index = 0
	case t == "text/html":
		index = 2
	case strings.HasPrefix(t, "text/"):
		index = 1
	case t == "application/xml" || strings.HasSuffix(t, "+xml"):
		index = 3
	case t == "application/octet-stream":
		index = 4
	case t != "":
		index = 5
	}
	v[9+index] = 1
	return v
}
func mlMIME(headers map[string][]string) string {
	v := headerValue(headers, "Content-Type")
	t, _, err := mime.ParseMediaType(v)
	if err != nil {
		return ""
	}
	return t
}
func MLEmbeddingText(r model.ExchangeResult) (string, string, string) {
	if r.BodyTruncated || len(r.RespBody) > ml.MaxEmbeddingBody {
		return "", "truncated", "EMBEDDING_BODY_LIMIT"
	}

	if !CompleteResponse(r) {
		return "", "unavailable", "INCOMPLETE_RESPONSE"
	}

	if len(r.RespBody) == 0 {
		return "", "missing", "BODY_MISSING"
	}

	if !utf8.Valid(r.RespBody) {
		return "", "unsupported", "NON_TEXT_BODY"
	}

	for _, x := range string(r.RespBody) {
		if unicode.IsControl(x) && x != '\n' && x != '\r' && x != '\t' {
			return "", "unsupported", "NON_TEXT_BODY"
		}
	}

	t, params, err := mime.ParseMediaType(headerValue(r.RespHeaders, "Content-Type"))
	textual := strings.HasPrefix(t, "text/") || t == "application/json" || strings.HasSuffix(t, "+json") || t == "application/xml" || strings.HasSuffix(t, "+xml")
	if err != nil || !textual {
		return "", "unsupported", "NON_TEXT_BODY"
	}

	charset := strings.ToLower(params["charset"])
	if charset != "" && charset != "utf-8" && charset != "us-ascii" {
		return "", "unsupported", "NON_UTF8_CHARSET"
	}

	if encoding := headerValue(r.RespHeaders, "Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		return "", "unsupported", "ENCODED_BODY"
	}

	return string(r.RespBody), "ready", ""
}
