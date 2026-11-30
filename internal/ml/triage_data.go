package ml

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

const (
	TriageFeatureSchemaVersion = 2
	TriageAlgorithmVersion     = "triage-rf-pairwise-v2"
	TriageEncoderVersion       = "triage-tabular-v2"
	TriageClassifierVersion    = "human-fp-random-forest-v2"
	TriageRankerVersion        = "human-priority-pairwise-v2"
	TriageDBSCANVersion        = "cosine-dbscan-v1"
	MaxTriageExamples          = 1000
	MaxTriageFeatures          = 128
	MaxTriageModelBytes        = 2 << 20
	MaxTriagePairs             = 4096
)

var (
	ErrTriageLimits   = errors.New("TRIAGE_LIMIT_EXCEEDED")
	ErrTriageDataset  = errors.New("INVALID_TRIAGE_DATASET")
	ErrTriageFeatures = errors.New("INVALID_TRIAGE_FEATURES")
	ErrTriageLeakage  = errors.New("TRIAGE_DATASET_LEAKAGE")
	ErrTriageConflict = errors.New("TRIAGE_INPUT_REVIEW_CONFLICT")
	ErrTriageModel    = errors.New("INVALID_TRIAGE_MODEL")
)

var triageNumericNames = []string{
	"body_bytes_delta", "body_bytes_ratio", "candidate_body_bytes",
	"candidate_header_count", "candidate_latency_ms", "candidate_samples",
	"candidate_status", "candidate_status_variants", "control_body_bytes",
	"control_header_count", "control_latency_ms", "control_samples",
	"control_status", "control_status_variants", "header_count_delta",
	"header_count_ratio", "initial_response_observed_ms", "latency_ms_delta",
	"latency_ms_ratio", "partial_body_samples", "path_segments", "query_parameters",
	"request_captured_bytes", "timeout_samples", "transport_error_samples",
}

var triageCategoricalNames = []string{"finding_type", "method"}

var triageNewNumericNames = []string{
	"baseline_body_correlation", "baseline_body_pairs", "baseline_latency_correlation",
	"baseline_latency_pairs", "reproducibility_rate", "reproduction_completed_runs", "reproduction_matched_runs",
}

var triageNewFeatureNames = []string{
	"baseline_body_correlation", "baseline_body_pairs", "baseline_latency_correlation",
	"baseline_latency_pairs", "endpoint_pattern", "mutation_type", "reproducibility_rate",
	"reproduction_completed_runs", "reproduction_matched_runs",
}

type triageSchemaSpec struct {
	numeric, categorical                   []string
	algorithm, encoder, classifier, ranker string
}

// Versioned layouts share learning code while legacy artifacts keep exact meaning.
func triageSchema(version int) (triageSchemaSpec, bool) {
	switch version {
	case 1:
		return triageSchemaSpec{triageNumericNames, triageCategoricalNames,
			"triage-rf-pairwise-v1", "triage-tabular-v1", "human-fp-random-forest-v1", "human-priority-pairwise-v1"}, true
	case 2:
		numeric := append(append([]string{}, triageNumericNames...), triageNewNumericNames...)
		sort.Strings(numeric)
		categorical := append(append([]string{}, triageCategoricalNames...), "endpoint_pattern", "mutation_type")
		return triageSchemaSpec{numeric, categorical, TriageAlgorithmVersion, TriageEncoderVersion, TriageClassifierVersion, TriageRankerVersion}, true
	default:
		return triageSchemaSpec{}, false
	}
}

// These vocabularies admit protocol metadata only, never arbitrary HTTP strings.
func safeTriageCategory(name, value string) bool {
	if name == "method" {
		switch value {
		case "GET", "HEAD", "POST", "PUT", "DELETE", "CONNECT", "OPTIONS", "TRACE", "PATCH", "OTHER":
			return true
		}
		return false
	}
	if name == "endpoint_pattern" {
		switch value {
		case "root", "literal", "parameterized", "static", "auth":
			return true
		}
		return false
	}
	if name == "mutation_type" {
		switch value {
		case "uri", "header", "json", "param", "xml", "multipart", "auth", "cors",
			"encoding", "graphql", "grammar", "primitive", "sequence", "combined", "other":
			return true
		}
		return false
	}
	if name != "finding_type" {
		return false
	}
	switch model.FindingType(value) {
	case model.FindingTimeout, model.FindingServerError, model.FindingLatencyRegression,
		model.FindingRegexMatch, model.FindingStatusCodeChange, model.FindingResponseSize,
		model.FindingHeaderChange, model.FindingResponseDiff, model.FindingConnectionError,
		model.FindingOpenRedirect, model.FindingReflection, model.FindingIsolationForest,
		model.FindingEmbedding:
		return true
	}
	return false
}

func DefaultTriageTrainConfig() model.MLTriageTrainConfig {
	return model.MLTriageTrainConfig{Seed: 42, Trees: 32, MaxDepth: 6, RankIterations: 100}
}

func ResolveTriageTrainConfig(c model.MLTriageTrainConfig) (model.MLTriageTrainConfig, error) {
	if c.Trees == 0 {
		c.Trees = 32
	}
	if c.MaxDepth == 0 {
		c.MaxDepth = 6
	}
	if c.RankIterations == 0 {
		c.RankIterations = 100
	}
	if c.Seed < 0 || c.Seed > math.MaxInt32 || c.Trees < 8 || c.Trees > 32 || c.MaxDepth < 2 || c.MaxDepth > 6 || c.RankIterations < 20 || c.RankIterations > 200 {
		return c, ErrTriageLimits
	}
	return c, nil
}

func triageLimitations() []string {
	return []string{"advisory_only", "real_labeled_quality_unverified", "uncalibrated_false_positive_score", "not_exploitability", "normalized_endpoint_grouping_not_root_cause_independence"}
}

type triageObservation struct {
	numeric          map[string]float64
	categorical      map[string]string
	missing          []string
	missingCandidate bool
}

type triageRow struct {
	sample      model.MLTriageSample
	observation triageObservation
	x           []float64
}

func triageDigest(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Numeric JSON types are normalized before hashing, fitting or comparison.
func triageNumber(v any) (float64, bool) {
	var n float64
	switch x := v.(type) {
	case float64:
		n = x
	case float32:
		n = float64(x)
	case int:
		n = float64(x)
	case int8:
		n = float64(x)
	case int16:
		n = float64(x)
	case int32:
		n = float64(x)
	case int64:
		n = float64(x)
	case uint:
		n = float64(x)
	case uint8:
		n = float64(x)
	case uint16:
		n = float64(x)
	case uint32:
		n = float64(x)
	case uint64:
		n = float64(x)
	case json.Number:
		var err error
		n, err = strconv.ParseFloat(string(x), 64)
		if err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	// Canonical JSON must not distinguish signed numeric zero.
	if n == 0 {
		n = 0
	}
	return n, !math.IsNaN(n) && !math.IsInf(n, 0) && math.Abs(n) <= 1e12
}

func triageObservationFrom(f *model.FindingFeatures) (triageObservation, error) {
	o := triageObservation{numeric: map[string]float64{}, categorical: map[string]string{}}
	if f == nil {
		return o, ErrTriageFeatures
	}
	spec, supported := triageSchema(f.SchemaVersion)
	limit := 32
	if f.SchemaVersion == 2 {
		limit = 64
	}
	if !supported || !triageDigest(f.InputSHA256) || len(f.Values) > limit || len(f.Missing) > limit {
		return o, ErrTriageFeatures
	}
	for name, v := range f.Values {
		if index := sort.SearchStrings(spec.numeric, name); index < len(spec.numeric) && spec.numeric[index] == name {
			n, ok := triageNumber(v)
			signed := strings.HasSuffix(name, "_delta") || name == "baseline_body_correlation" || name == "baseline_latency_correlation"
			if !ok || n < 0 && !signed {
				return o, ErrTriageFeatures
			}
			if (name == "candidate_status" || name == "control_status") && (n < 100 || n > 599 || math.Trunc(n) != n) {
				return o, ErrTriageFeatures
			}
			if !validTriageV2Number(name, n) {
				return o, ErrTriageFeatures
			}
			o.numeric[name] = n
		} else if triageHasName(spec.categorical, name) {
			s, ok := v.(string)
			if !ok || !safeTriageCategory(name, s) {
				return o, ErrTriageFeatures
			}
			o.categorical[name] = s
		} else {
			return o, ErrTriageFeatures
		}
	}
	seen := map[string]bool{}
	for _, name := range f.Missing {
		index := sort.SearchStrings(spec.numeric, name)
		if name != "candidate_observation" && !triageHasName(spec.categorical, name) && (index >= len(spec.numeric) || spec.numeric[index] != name) {
			return o, ErrTriageFeatures
		}
		if _, exists := f.Values[name]; exists || seen[name] {
			return o, ErrTriageFeatures
		}
		seen[name] = true
		o.missingCandidate = o.missingCandidate || name == "candidate_observation"
		o.missing = append(o.missing, name)
	}
	if o.missingCandidate && len(f.Values) != 0 {
		return o, ErrTriageFeatures
	}
	if f.SchemaVersion == 2 && !o.missingCandidate && !validTriageV2Observation(o, seen) {
		return o, ErrTriageFeatures
	}
	sort.Strings(o.missing)
	return o, nil
}

func triageHasName(names []string, name string) bool {
	for _, candidate := range names {
		if candidate == name {
			return true
		}
	}
	return false
}

func validTriageV2Number(name string, n float64) bool {
	switch name {
	case "baseline_body_correlation", "baseline_latency_correlation":
		return n >= -1 && n <= 1
	case "baseline_body_pairs", "baseline_latency_pairs", "reproduction_matched_runs":
		return n >= 0 && n <= 20 && math.Trunc(n) == n
	case "reproduction_completed_runs":
		return n >= 3 && n <= 20 && math.Trunc(n) == n
	case "reproducibility_rate":
		return n >= 0 && n <= 1
	}
	return true
}

// Native v2 snapshots state missing observations explicitly, never as defaults.
func validTriageV2Observation(o triageObservation, missing map[string]bool) bool {
	for _, name := range triageNewFeatureNames {
		_, numeric := o.numeric[name]
		_, categorical := o.categorical[name]
		if !numeric && !categorical && !missing[name] {
			return false
		}
	}
	for _, prefix := range []string{"baseline_body", "baseline_latency"} {
		pairs, present := o.numeric[prefix+"_pairs"]
		if _, coefficient := o.numeric[prefix+"_correlation"]; coefficient && (!present || pairs < 3) {
			return false
		}
	}
	rate, hasRate := o.numeric["reproducibility_rate"]
	completed, hasCompleted := o.numeric["reproduction_completed_runs"]
	matched, hasMatched := o.numeric["reproduction_matched_runs"]
	if hasRate != hasCompleted || hasRate != hasMatched {
		return false
	}
	return !hasRate || matched <= completed && math.Abs(rate-matched/completed) <= 1e-12
}

func canonicalTriageSample(s model.MLTriageSample, o triageObservation) model.MLTriageSample {
	s.Example.Features = map[string]any{}
	for k, v := range o.numeric {
		s.Example.Features[k] = v
	}
	for k, v := range o.categorical {
		s.Example.Features[k] = v
	}
	s.Example.Missing = append([]string(nil), o.missing...)
	if s.Example.Priority != nil {
		p := *s.Example.Priority
		s.Example.Priority = &p
	}
	return s
}

// TriageDatasetDigest binds stored human-review snapshots to the original fit.
func TriageDatasetDigest(ctx context.Context, samples []model.MLTriageSample) (string, error) {
	_, digest, _, err := prepareTriage(ctx, samples)
	return digest, err
}

// Exact input identity and declared endpoint groups protect the held-out splits.
func prepareTriage(ctx context.Context, samples []model.MLTriageSample) ([]triageRow, string, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", 0, err
	}
	if len(samples) > MaxTriageExamples {
		return nil, "", 0, ErrTriageLimits
	}
	rows := make([]triageRow, 0, len(samples))
	findingIDs, reviewIDs := map[string]bool{}, map[string]bool{}
	groups, inputs := map[string]string{}, map[string]string{}
	for _, s := range samples {
		if err := ctx.Err(); err != nil {
			return nil, "", 0, err
		}
		e := s.Example
		finding, err := uuid.Parse(e.FindingID)
		review, reviewErr := uuid.Parse(s.ReviewID)
		_, supported := triageSchema(e.FeatureSchemaVersion)
		if err != nil || reviewErr != nil || finding == uuid.Nil || review == uuid.Nil || findingIDs[finding.String()] || reviewIDs[review.String()] || s.Source != "human_review" || e.SchemaVersion != 1 || !supported || e.ReviewRevision < 1 || e.ReviewRevision > 1000000000 || !triageDigest(e.InputSHA256) || !triageDigest(e.GroupSHA256) || e.Label != "true_positive" && e.Label != "false_positive" || e.Split != "train" && e.Split != "validation" && e.Split != "test" || e.Priority != nil && (*e.Priority < 0 || *e.Priority > 3) {
			return nil, "", 0, ErrTriageDataset
		}
		findingIDs[finding.String()], reviewIDs[review.String()] = true, true
		for _, pair := range []struct {
			values map[string]string
			key    string
		}{{groups, e.GroupSHA256}, {inputs, e.InputSHA256}} {
			if previous, ok := pair.values[pair.key]; ok && previous != e.Split {
				return nil, "", 0, ErrTriageLeakage
			}
			pair.values[pair.key] = e.Split
		}
		o, err := triageObservationFrom(&model.FindingFeatures{SchemaVersion: e.FeatureSchemaVersion, InputSHA256: e.InputSHA256, Values: e.Features, Missing: e.Missing})
		if err != nil || o.missingCandidate {
			return nil, "", 0, ErrTriageFeatures
		}
		s.Example.FindingID, s.ReviewID = finding.String(), review.String()
		rows = append(rows, triageRow{sample: canonicalTriageSample(s, o), observation: o})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].sample.Example.FindingID < rows[j].sample.Example.FindingID })
	all := make([]model.MLTriageSample, len(rows))
	for i := range rows {
		all[i] = rows[i].sample
	}
	data, err := json.Marshal(all)
	if err != nil || len(data) > 16<<20 {
		return nil, "", 0, ErrTriageLimits
	}
	hash := sha256.Sum256(data)
	byInput := map[string]int{}
	kept := make([]triageRow, 0, len(rows))
	duplicates := 0
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return nil, "", 0, err
		}
		e := row.sample.Example
		if index, exists := byInput[e.InputSHA256]; exists {
			old := kept[index].sample.Example
			a, _ := json.Marshal(struct {
				Values  map[string]any
				Missing []string
			}{old.Features, old.Missing})
			b, _ := json.Marshal(struct {
				Values  map[string]any
				Missing []string
			}{e.Features, e.Missing})
			if old.FeatureSchemaVersion != e.FeatureSchemaVersion || old.Label != e.Label || string(a) != string(b) || old.GroupSHA256 != e.GroupSHA256 || old.Priority != nil && e.Priority != nil && *old.Priority != *e.Priority {
				return nil, "", 0, ErrTriageConflict
			}
			if old.Priority == nil {
				kept[index].sample.Example.Priority = e.Priority
			}
			duplicates++
			continue
		}
		byInput[e.InputSHA256] = len(kept)
		kept = append(kept, row)
	}
	return kept, hex.EncodeToString(hash[:]), duplicates, nil
}

func signedTriageLog(v float64) float64 { return math.Copysign(math.Log1p(math.Abs(v)), v) }

// Every fitted scale and categorical bucket comes exclusively from train rows.
func fitTriageEncoder(rows []triageRow) model.MLTriageEncoder {
	spec, _ := triageSchema(TriageFeatureSchemaVersion)
	e := model.MLTriageEncoder{Version: TriageEncoderVersion}
	for _, name := range spec.numeric {
		sum, count := 0.0, 0
		for _, row := range rows {
			if v, ok := row.observation.numeric[name]; ok {
				sum += signedTriageLog(v)
				count++
			}
		}
		mean := 0.0
		if count > 0 {
			mean = sum / float64(count)
		}
		variance := 0.0
		for _, row := range rows {
			if v, ok := row.observation.numeric[name]; ok {
				d := signedTriageLog(v) - mean
				variance += d * d
			}
		}
		scale := 1.0
		if count > 1 && variance > 1e-18 {
			scale = math.Sqrt(variance / float64(count))
		}
		e.Numeric = append(e.Numeric, model.MLTriageNumericEncoding{Name: name, Mean: mean, Scale: scale})
	}
	for _, name := range spec.categorical {
		seen := map[string]bool{}
		for _, row := range rows {
			if value, ok := row.observation.categorical[name]; ok {
				seen[value] = true
			}
		}
		vocabulary := []string{}
		for v := range seen {
			vocabulary = append(vocabulary, v)
		}
		sort.Strings(vocabulary)
		e.Categorical = append(e.Categorical, model.MLTriageCategoricalEncoding{Name: name, Vocabulary: vocabulary})
	}
	e.Dimension = 2 * len(e.Numeric)
	for _, c := range e.Categorical {
		e.Dimension += len(c.Vocabulary) + 2
	}
	return e
}

func encodeTriage(e model.MLTriageEncoder, o triageObservation) []float64 {
	x := make([]float64, e.Dimension)
	index := 0
	for _, n := range e.Numeric {
		v, ok := o.numeric[n.Name]
		if ok {
			x[index] = math.Max(-8, math.Min(8, (signedTriageLog(v)-n.Mean)/n.Scale))
		} else {
			x[index+1] = 1
		}
		index += 2
	}
	for _, c := range e.Categorical {
		value, ok := o.categorical[c.Name]
		bucket := len(c.Vocabulary)
		if !ok {
			bucket++
		} else if i := sort.SearchStrings(c.Vocabulary, value); i < len(c.Vocabulary) && c.Vocabulary[i] == value {
			bucket = i
		}
		x[index+bucket] = 1
		index += len(c.Vocabulary) + 2
	}
	return x
}

func triageSplit(rows []triageRow, split string) []triageRow {
	selected := []triageRow{}
	for _, row := range rows {
		if row.sample.Example.Split == split {
			selected = append(selected, row)
		}
	}
	return selected
}

func triageCounts(rows []triageRow) model.MLTriageSplitCounts {
	c := model.MLTriageSplitCounts{Examples: len(rows)}
	groups, priorityGroups, levels := map[string]bool{}, map[string]bool{}, map[int]bool{}
	fpGroups, tpGroups := map[string]bool{}, map[string]bool{}
	for _, row := range rows {
		e := row.sample.Example
		groups[e.GroupSHA256] = true
		if e.Label == "false_positive" {
			c.FalsePositive++
			fpGroups[e.GroupSHA256] = true
		} else {
			c.TruePositive++
			tpGroups[e.GroupSHA256] = true
		}
		if e.Priority != nil {
			c.PriorityExamples++
			priorityGroups[e.GroupSHA256] = true
			levels[*e.Priority] = true
		}
	}
	c.Groups, c.PriorityGroups, c.PriorityLevels = len(groups), len(priorityGroups), len(levels)
	c.FalsePositiveGroups, c.TruePositiveGroups = len(fpGroups), len(tpGroups)
	return c
}
