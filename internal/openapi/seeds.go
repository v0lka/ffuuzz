package openapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
)

func generateSeeds(ctx context.Context, parsed ParseResult, rawSpec []byte, opts Options) ([]model.RecordingSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	parsed.ctx = ctx
	if len(parsed.normalized) > 0 {
		var err error
		parsed.rawRoot, err = rawDocument(parsed)
		if err != nil {
			return nil, err
		}
	}
	doc := parsed.Document
	if doc == nil || doc.Paths == nil || doc.Paths.Len() == 0 {
		return nil, fmt.Errorf("OpenAPI document contains no paths")
	}
	baseOverride, err := parseBaseOverride(opts.BaseURL)
	if err != nil {
		return nil, err
	}

	type group struct {
		target  model.TargetInfo
		entries []model.Exchange
	}
	groups := make(map[string]*group)
	paths := slices.Sorted(maps.Keys(doc.Paths.Map()))
	startedBase := time.Now().UTC()
	seq := 0
	totalBytes := 0

	for _, specPath := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pathItem := doc.Paths.Value(specPath)
		if pathItem == nil {
			continue
		}
		operations := pathItem.Operations()
		methods := slices.Sorted(maps.Keys(operations))
		for _, method := range methods {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			op := operations[method]
			if op == nil {
				continue
			}
			base, err := operationBaseURL(doc, pathItem, op, baseOverride)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", method, specPath, err)
			}
			ex, err := buildExchange(specPath, strings.ToUpper(method), pathItem, op, base, startedBase.Add(time.Duration(seq)*time.Millisecond), parsed)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", method, specPath, err)
			}
			seq++
			if seq > 10000 {
				return nil, fmt.Errorf("OpenAPI exceeds 10000 operations")
			}
			encoded, err := json.Marshal(ex)
			if err != nil {
				return nil, fmt.Errorf("encode generated exchange: %w", err)
			}
			totalBytes += len(encoded)
			if totalBytes > 20<<20 {
				return nil, fmt.Errorf("generated seed corpus exceeds 20 MiB")
			}

			port := portForBase(base)
			targetPath := endpoint.NormalizePath(ex.Request.Path)
			key := strings.Join([]string{strings.ToLower(base.Scheme), strings.ToLower(base.Hostname()), strconv.Itoa(port), targetPath}, "|")
			g := groups[key]
			if g == nil {
				g = &group{target: model.TargetInfo{Scheme: strings.ToLower(base.Scheme), Host: base.Hostname(), Port: port, Path: targetPath}}
				groups[key] = g
			}
			g.entries = append(g.entries, ex)
		}
	}
	if len(groups) == 0 {
		return nil, fmt.Errorf("OpenAPI document contains no supported operations")
	}

	specHash := sha256.Sum256(rawSpec)
	keys := slices.Sorted(maps.Keys(groups))
	sessions := make([]model.RecordingSession, 0, len(keys))
	for _, key := range keys {
		g := groups[key]
		createdAt := startedBase
		if len(g.entries) > 0 {
			createdAt = g.entries[0].StartedAt
		}
		// A normalized route is insufficient: different server prefixes can
		// share it. Hash actual seed contents while excluding generated clocks.
		identityEntries := append([]model.Exchange(nil), g.entries...)
		for i := range identityEntries {
			identityEntries[i].StartedAt = time.Time{}
		}
		identityData, err := json.Marshal(identityEntries)
		if err != nil {
			return nil, err
		}
		contentHash := sha256.Sum256(identityData)
		idMaterial := fmt.Sprintf("ffuuzz-openapi:%s:%s:%s", key, hex.EncodeToString(specHash[:]), hex.EncodeToString(contentHash[:]))
		sessions = append(sessions, model.RecordingSession{
			SchemaVersion: 1,
			Kind:          model.RecordingIndependent,
			Source:        "openapi",
			ID:            uuid.NewSHA1(uuid.NameSpaceURL, []byte(idMaterial)).String(),
			CreatedAt:     createdAt,
			Target:        g.target,
			Entries:       g.entries,
			EntryCount:    len(g.entries),
		})
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return sessions, nil
}
