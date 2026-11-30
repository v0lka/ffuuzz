package mutate

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"math"
	"math/rand"
	"mime"
	"mime/multipart"
	"net/url"
	"strconv"
	"strings"

	"ffuuzz/internal/model"
)

type SchemaAwareMutator struct {
	MaxURLLen  int
	MaxHdrLen  int
	MaxBodyLen int
}

func (m *SchemaAwareMutator) Mutate(ex model.Exchange, rng *rand.Rand, intensity float64) MutationResult {
	original := cloneExchange(ex)
	if rng == nil || intensity <= 0 || math.IsNaN(intensity) {
		return mutationOutcome(original, MutationSkipped, "disabled_or_missing_rng")
	}
	if len(ex.Request.SchemaHints) == 0 {
		return mutationOutcome(original, MutationSkipped, "no_schema_hints")
	}
	if len(ex.Request.SchemaHints) > 4096 {
		return mutationOutcome(original, MutationSkipped, "schema_hint_budget_exceeded")
	}
	for _, idx := range rng.Perm(len(ex.Request.SchemaHints)) {
		hint := ex.Request.SchemaHints[idx]
		text, typed, op := schemaBoundaryValue(hint, rng)
		mutated := cloneExchange(original)
		if applySchemaHint(&mutated, hint, text, typed, m.MaxBodyLen) {
			result := finishMutation(original, mutated, "schema", strings.TrimPrefix(op, "schema:"), "semantic", m.MaxURLLen, m.MaxHdrLen, m.MaxBodyLen)
			if result.Status == MutationApplied {
				for i := range result.Changes {
					result.Changes[i].Target = hint.Name
					result.Changes[i].JSONPointer = hint.JSONPointer
				}
				return result
			}
		}
	}
	return mutationOutcome(original, MutationNoOp, "no_applicable_schema_change")
}

func schemaBoundaryValue(h model.ParameterHint, rng *rand.Rand) (string, any, string) {
	if len(h.Enum) > 0 {
		v := "__ffuuzz_invalid_enum__"
		return v, v, "schema:enum_boundary"
	}
	switch h.Type {
	case "integer":
		candidates := []json.Number{"0", "-1", "2147483647", "-2147483648"}
		if h.Maximum != nil && !math.IsNaN(*h.Maximum) && !math.IsInf(*h.Maximum, 0) {
			v := math.Floor(*h.Maximum) + 1
			candidates = append(candidates, json.Number(strconv.FormatFloat(v, 'f', 0, 64)))
		}
		if h.Minimum != nil && !math.IsNaN(*h.Minimum) && !math.IsInf(*h.Minimum, 0) {
			v := math.Ceil(*h.Minimum) - 1
			candidates = append(candidates, json.Number(strconv.FormatFloat(v, 'f', 0, 64)))
		}
		v := candidates[rng.Intn(len(candidates))]
		return v.String(), v, "schema:integer_boundary"
	case "number":
		candidates := []float64{0, -1, math.MaxFloat32, -math.MaxFloat32}
		if h.Maximum != nil {
			candidates = append(candidates, math.Nextafter(*h.Maximum, math.Inf(1)))
		}
		if h.Minimum != nil {
			candidates = append(candidates, math.Nextafter(*h.Minimum, math.Inf(-1)))
		}
		v := candidates[rng.Intn(len(candidates))]
		return strconv.FormatFloat(v, 'g', -1, 64), v, "schema:number_boundary"
	case "boolean":
		v := !strings.EqualFold(h.OriginalValue, "true")
		return strconv.FormatBool(v), v, "schema:boolean_boundary"
	case "string", "":
		if strings.EqualFold(h.Format, "email") {
			v := "user+%27OR%271%27=%271@example.com"
			return v, v, "schema:email_injection"
		}
		if h.MaxLength != nil && *h.MaxLength < 1<<20 {
			v := strings.Repeat("A", int(*h.MaxLength)+1)
			return v, v, "schema:string_max_boundary"
		}
		if h.MinLength != nil && *h.MinLength > 0 && *h.MinLength <= 1<<20 {
			v := strings.Repeat("A", int(*h.MinLength)-1)
			return v, v, "schema:string_min_boundary"
		}
		v := "'\"><script>alert(1)</script>"
		return v, v, "schema:string_injection"
	default:
		v := "__ffuuzz_boundary__"
		return v, v, "schema:type_boundary"
	}
}

func applySchemaHint(ex *model.Exchange, h model.ParameterHint, text string, typed any, maxBodyLen int) bool {
	// Content-based JSON parameters must retain JSON types before wire escaping.
	media, _, _ := mime.ParseMediaType(h.ContentType)
	if h.Location != "body" && h.Location != "form" && (media == "application/json" || strings.HasSuffix(media, "+json")) {
		encoded, err := json.Marshal(typed)
		if err != nil {
			return false
		}
		text = string(encoded)
	}
	switch h.Location {
	case "query":
		updated, ok := mutateSchemaParam(ex.Request.Query, h, text, h.Required)
		if ok {
			ex.Request.Query = updated
		}
		return ok
	case "header":
		if !mutableHeader(h.Name) {
			return false
		}
		if ex.Request.Headers == nil {
			ex.Request.Headers = make(map[string][]string)
		}
		setHeader(ex.Request.Headers, h.Name, text)
		return true
	case "cookie":
		// Cookie values retain URI escaping, including JSON quotes and separators.
		name := strings.ReplaceAll(url.QueryEscape(h.Name), "+", "%20")
		value := strings.ReplaceAll(url.QueryEscape(text), "+", "%20")
		changed := mutateCookieHint(ex, name, value)
		if changed {
			if ex.ReplayState == nil {
				ex.ReplayState = &model.ReplayState{}
			}
			ex.ReplayState.SuppressCookies = true
		}
		return changed
	case "path":
		if h.OriginalValue == "" {
			return false
		}
		segments := strings.Split(ex.Request.Path, "/")
		oldEscaped := url.PathEscape(h.OriginalValue)
		if h.SerializedValue != "" {
			oldEscaped = h.SerializedValue
		}
		index := -1
		if h.PathTemplate != "" {
			template := strings.Split(h.PathTemplate, "/")
			offset := len(segments) - len(template)
			if offset < 0 {
				return false
			}
			// A server prefix replaces the leading empty segment of a rooted template.
			for i, part := range template {
				if i == 0 && part == "" {
					continue
				}
				if part == "{"+h.Name+"}" {
					index = offset + i
					continue
				}
				if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
					continue
				}
				if segments[offset+i] != part {
					return false
				}
			}
		} else {
			for i, part := range segments {
				if part == oldEscaped || part == h.OriginalValue {
					index = i
					break
				}
			}
		}
		if index < 0 || index >= len(segments) || (segments[index] != oldEscaped && segments[index] != h.OriginalValue) {
			return false
		}
		// Style punctuation belongs to the parameter, not to its scalar value.
		encoded := strings.ReplaceAll(url.QueryEscape(text), "+", "%20")
		if h.ContentType == "" {
			switch h.PathStyle {
			case "", "simple":
			case "label":
				encoded = "." + encoded
			case "matrix":
				encoded = ";" + strings.ReplaceAll(url.QueryEscape(h.Name), "+", "%20") + "=" + encoded
			default:
				return false
			}
		}
		segments[index] = encoded
		ex.Request.Path = strings.Join(segments, "/")
		return true
	case "form":
		ct := contentType(*ex)
		if strings.Contains(ct, "application/x-www-form-urlencoded") {
			body, ok := decodedBody(*ex, maxBodyLen)
			if !ok {
				return false
			}
			updated, ok := mutateSchemaParam(string(body), h, text, true)
			if !ok || len(updated) > bodyBudget(maxBodyLen) {
				return false
			}
			ex.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(updated))
			deleteHeader(ex.Request.Headers, "Content-Length")
			return true
		}
		if strings.Contains(ct, "multipart/form-data") {
			return mutateMultipartSchemaField(ex, h.Name, text, maxBodyLen)
		}
		return false
	case "body":
		body, ok := decodedBody(*ex, maxBodyLen)
		if !ok || len(body) == 0 || !json.Valid(body) {
			return false
		}
		parser := jsonSpanParser{body: body}
		if _, err := parser.parse("", 0); err != nil {
			return false
		}
		replacement, err := json.Marshal(typed)
		if err != nil {
			return false
		}
		for _, node := range parser.nodes {
			if node.pointer != h.JSONPointer {
				continue
			}
			if len(body)-(node.end-node.start)+len(replacement) > bodyBudget(maxBodyLen) {
				return false
			}
			out := append([]byte(nil), body[:node.start]...)
			out = append(out, replacement...)
			out = append(out, body[node.end:]...)
			ex.Request.BodyB64 = base64.StdEncoding.EncodeToString(out)
			deleteHeader(ex.Request.Headers, "Content-Length")
			return true
		}
	}
	return false
}

func mutateMultipartSchemaField(ex *model.Exchange, name, value string, maxBodyLen int) bool {
	body, ok := decodedBody(*ex, maxBodyLen)
	if !ok {
		return false
	}
	_, params, err := mime.ParseMediaType(firstHeaderValue(ex.Request.Headers, "Content-Type"))
	if err != nil || params["boundary"] == "" {
		return false
	}
	boundary := params["boundary"]
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	var out bytes.Buffer
	writer := multipart.NewWriter(&out)
	if err := writer.SetBoundary(boundary); err != nil {
		return false
	}
	changed := false
	reachedEOF := false
	for parts := 0; parts < 256; parts++ {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			reachedEOF = true
			break
		}
		if err != nil {
			return false
		}
		payload, err := io.ReadAll(io.LimitReader(part, int64(bodyBudget(maxBodyLen))+1))
		if err != nil || len(payload) > bodyBudget(maxBodyLen) {
			return false
		}
		if part.FormName() == name {
			payload = []byte(value)
			changed = true
		}
		dst, err := writer.CreatePart(part.Header)
		if err != nil {
			return false
		}
		if _, err := dst.Write(payload); err != nil {
			return false
		}
	}
	if err := writer.Close(); err != nil || !reachedEOF || !changed || out.Len() > bodyBudget(maxBodyLen) {
		return false
	}
	ex.Request.BodyB64 = base64.StdEncoding.EncodeToString(out.Bytes())
	deleteHeader(ex.Request.Headers, "Content-Length")
	return true
}

func mutateCookieHint(ex *model.Exchange, name, value string) bool {
	raw := firstHeaderValue(ex.Request.Headers, "Cookie")
	parts := strings.Split(raw, ";")
	found := false
	for i, part := range parts {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 && kv[0] == name {
			parts[i] = name + "=" + value
			found = true
		}
	}
	if !found {
		parts = append(parts, name+"="+value)
	}
	if ex.Request.Headers == nil {
		ex.Request.Headers = make(map[string][]string)
	}
	setHeader(ex.Request.Headers, "Cookie", strings.Join(parts, "; "))
	return true
}

// Select one recorded occurrence without normalizing neighboring wire bytes.
func mutateSchemaParam(raw string, hint model.ParameterHint, value string, allowMissing bool) (string, bool) {
	params, err := rawParams(raw)
	if err != nil {
		return "", false
	}
	var target *rawParam
	named := false
	media, _, _ := mime.ParseMediaType(hint.ContentType)
	jsonContent := media == "application/json" || strings.HasSuffix(media, "+json")
	for i := range params {
		p := &params[i]
		if p.key != hint.Name {
			continue
		}
		named = true
		decoded, _ := url.QueryUnescape(p.value) // rawParams already validated escapes.
		if jsonContent && strings.HasPrefix(strings.TrimSpace(decoded), `"`) {
			// OpenAPI stores a string example without its JSON wire quotes.
			var scalar string
			if json.Unmarshal([]byte(decoded), &scalar) == nil {
				decoded = scalar
			}
		}
		if hint.OriginalValue != "" && decoded != hint.OriginalValue {
			continue
		}
		if target != nil {
			return "", false // A hint without an occurrence cannot address identical duplicates.
		}
		target = p
	}
	if target == nil {
		if named || !allowMissing {
			return "", false
		}
		separator := ""
		if raw != "" {
			separator = "&"
		}
		return raw + separator + url.QueryEscape(hint.Name) + "=" + url.QueryEscape(value), true
	}
	key, _, _ := strings.Cut(raw[target.start:target.end], "=")
	return raw[:target.start] + key + "=" + url.QueryEscape(value) + raw[target.end:], true
}
