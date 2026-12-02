package triage

import (
	"errors"
	"fmt"

	"github.com/google/uuid"

	"ffuuzz/internal/model"
)

var ErrInsufficientEvidence = errors.New("insufficient finding evidence")

// BuildFindingEvidence is deterministic and performs no I/O or inference. It
// selects the matched occurrence before redaction, without the UI preview limit.
func BuildFindingEvidence(f *model.Finding, p *model.ArtifactPayload) *model.FindingEvidence {
	// Version 3 records the expanded finite error vocabulary; saved views stay intact.
	e := &model.FindingEvidence{SchemaVersion: 3, State: "insufficient_evidence", Limitations: []string{}, Samples: []model.EvidenceSample{}}
	if f == nil {
		e.Limitations = append(e.Limitations, "finding_missing")
		return e
	}
	e.FindingID, e.CampaignID, e.ArtifactID = evidenceID(f.ID), evidenceID(f.CampaignID), evidenceID(f.ArtifactID)
	switch f.Type {
	case model.FindingTimeout, model.FindingServerError, model.FindingLatencyRegression, model.FindingRegexMatch, model.FindingStatusCodeChange, model.FindingResponseSize, model.FindingHeaderChange, model.FindingResponseDiff, model.FindingConnectionError, model.FindingOpenRedirect, model.FindingReflection, model.FindingIsolationForest, model.FindingEmbedding:
		e.FindingType = f.Type
	}
	if p == nil {
		e.Limitations = append(e.Limitations, "artifact_missing")
		return e
	}
	if p.FindingID != "" && p.FindingID != f.ID || p.CampaignID != "" && p.CampaignID != f.CampaignID {
		e.Limitations = append(e.Limitations, "artifact_identity_mismatch")
		return e
	}
	index := f.Details.ExchangeIndex
	if p.MatchedExchangeIndex != nil {
		index = *p.MatchedExchangeIndex
	}
	if index < 0 || index >= len(p.Session.Entries) {
		e.Limitations = append(e.Limitations, "matched_exchange_missing")
		return e
	}
	ex := p.Session.Entries[index]
	if f.Type == model.FindingIsolationForest || f.Type == model.FindingEmbedding {
		e.MLScore = model.SafeMLScore(f.Details.ML)
		if e.MLScore == nil {
			e.MLScore = model.SafeMLScore(p.MLScore)
		}
	}
	source := fmt.Sprintf("artifact.session.entries[%d]", index)
	e.CandidateRequest = evidenceRequest(ex.Request, source+".request", index)
	e.CandidateResponse = evidenceResponse(ex, source+".response", index)
	if e.CandidateResponse == nil {
		e.Limitations = append(e.Limitations, "candidate_response_missing")
	}
	control, controlSource := p.FormalControlSession, "artifact.formal_control_session"
	switch f.Type {
	case model.FindingTimeout:
		control, controlSource = p.TimeoutControlSession, "artifact.timeout_control_session"
	case model.FindingServerError:
		control, controlSource = p.ServerErrorControlSession, "artifact.server_error_control_session"
	}
	controlIndex := index
	if p.ML != nil && (f.Type == model.FindingIsolationForest || f.Type == model.FindingEmbedding) {
		control = &p.ML.Control
		controlSource = "artifact.ml.control"
		controlIndex = p.ML.ControlIndex
		e.Limitations = append(e.Limitations, "ml_advisory_only")
	}
	if p.SequenceCriterion != nil {
		controlIndex = p.SequenceCriterion.ControlIndex
	}
	if control != nil && controlIndex >= 0 && controlIndex < len(control.Entries) {
		e.OriginalRequest = evidenceRequest(control.Entries[controlIndex].Request, fmt.Sprintf("%s.entries[%d].request", controlSource, controlIndex), controlIndex)
	} else {
		e.Limitations = append(e.Limitations, "original_request_missing")
	}

	// Reduced inputs have no replay response attached. Original bytes remain a
	// separately named historical observation, never the reduced request's reply.
	if m := p.Minimization; m != nil && m.Info != nil && m.Info.Changed {
		// Older artifacts may still carry a pre-reduction response here.
		// A reduced request's observation must come from its own controlled proof.
		if e.CandidateResponse != nil {
			e.CandidateResponse = nil
			e.Limitations = append(e.Limitations, "candidate_response_missing")
		}
		if index < len(m.Info.KeptOriginalIndices) && m.Info.KeptOriginalIndices[index] == m.OriginalMatchedExchangeIndex {
			oi := m.OriginalMatchedExchangeIndex
			if oi >= 0 && oi < len(m.OriginalSession.Entries) {
				e.OriginalResponse = evidenceResponse(m.OriginalSession.Entries[oi], fmt.Sprintf("artifact.minimization.original_session.entries[%d].response", oi), oi)
			}
		}
		e.Limitations = append(e.Limitations, "request_was_minimized")
	}

	// Prefer the reduced proof, then the latest persisted finding, then the
	// artifact's original proof. Each sample carries its actual source path.
	timeouts, servers, formal := f.Details.TimeoutEvidence, f.Details.ServerErrorEvidence, f.Details.FormalEvidence
	proofSource := "finding.details"
	if m := p.Minimization; m != nil && m.Info != nil && m.Info.Changed {
		timeouts, servers, formal = m.Info.TimeoutEvidence, m.Info.ServerErrorEvidence, m.Info.FormalEvidence
		proofSource = "artifact.minimization.info"
	} else if timeouts == nil && servers == nil && formal == nil {
		timeouts, servers = p.FailureCriterion.TimeoutEvidence, p.FailureCriterion.ServerErrorEvidence
		if p.FailureCriterion.FormalDetails != nil {
			formal = p.FailureCriterion.FormalDetails.FormalEvidence
		}
		proofSource = "artifact.failure_criterion"
	}
	// Keep feature-only observations private and tied to this exact selected proof.
	e.FeatureContext = &model.FindingFeatureContext{EndpointPattern: featureEndpointPattern(f.Endpoint), MutationType: featureMutationType(f, p)}
	switch {
	case f.Type == model.FindingTimeout && timeouts != nil:
		e.FeatureContext.Reproduction = featureTimeoutReproduction(proofSource+".timeout_evidence", timeouts)
	case f.Type == model.FindingServerError && servers != nil:
		e.FeatureContext.Reproduction = featureServerReproduction(proofSource+".server_error_evidence", servers)
	case formal != nil:
		formalSource := proofSource
		if formalSource == "artifact.failure_criterion" {
			formalSource += ".formal_details"
		}
		e.FeatureContext.Reproduction = featureFormalReproduction(formalSource+".formal_evidence", formal)
	}
	sampleLimit := false
	appendSample := func(sample model.EvidenceSample) {
		if len(e.Samples) < 60 {
			e.Samples = append(e.Samples, sample)
		} else {
			sampleLimit = true
		}
	}
	if f.Type == model.FindingTimeout && timeouts != nil {
		for i, s := range timeouts.Samples[:min(len(timeouts.Samples), 61)] {
			sample := evidenceSample(fmt.Sprintf("%s.timeout_evidence.samples[%d]", proofSource, i), s.Run, s.Role, s.Outcome, s.HTTPStatus, s.ObservedMs)
			applyCapture(&sample, s.Response)
			appendSample(sample)
		}
	} else if f.Type == model.FindingServerError && servers != nil {
		for i, s := range servers.Samples[:min(len(servers.Samples), 61)] {
			sample := evidenceSample(fmt.Sprintf("%s.server_error_evidence.samples[%d]", proofSource, i), s.Run, s.Role, s.Outcome, s.HTTPStatus, s.ObservedMs)
			// Stored 5xx snippets are partial captures, even if valid JSON.
			if s.ResponseSnippetB64 != "" {
				sample.Body = evidenceBody(s.ResponseSnippetB64, true)
			}
			applyCapture(&sample, s.Response)
			appendSample(sample)
		}
	} else if formal != nil {
		if proofSource == "artifact.failure_criterion" {
			proofSource += ".formal_details"
		}
		for i, s := range formal.Samples[:min(len(formal.Samples), 61)] {
			sample := evidenceSample(fmt.Sprintf("%s.formal_evidence.samples[%d]", proofSource, i), s.Run, s.Role, s.Outcome, s.HTTPStatus, s.ObservedMs)
			applyCapture(&sample, s.Response)
			appendSample(sample)
		}
	}
	if sampleLimit {
		e.Limitations = append(e.Limitations, "sample_limit")
	}
	// Counters alone cannot turn missing or unreachable trials into measurements.
	if r := e.FeatureContext.Reproduction; r != nil && !featureTrialsComplete(e.Samples, r.CompletedRuns) {
		e.FeatureContext.Reproduction = nil
	}
	observed, controls, fullControls := e.CandidateResponse != nil, false, true
	for _, s := range e.Samples {
		measured := (s.Outcome == "response" || s.Outcome == "server_error") && s.Status > 0 || s.Outcome == "timeout" || s.Outcome == "transport_error"
		if s.Role == "candidate" && measured {
			observed = true
		}
		if (s.Role == "control_before" || s.Role == "control_after") && measured {
			controls = true
			if s.Body.Truncated || s.Body.State == "not_captured" || s.Body.State == "missing" || s.Body.State == "invalid_base64" || s.Body.State == "size_limit" {
				fullControls = false
			}
		}
	}
	if !controls {
		e.Limitations = append(e.Limitations, "live_controls_missing")
	}
	// Control sessions contain recorded seed responses, not fresh controls.
	e.Limitations = append(e.Limitations, "raw_values_omitted")
	if !controls || !fullControls {
		e.Limitations = append(e.Limitations, "live_control_full_bodies_unavailable")
	}
	if observed {
		e.State = "ready"
	} else {
		e.Limitations = append(e.Limitations, "candidate_observation_missing")
	}
	return e
}

func evidenceID(id string) string {
	if id == "" {
		return ""
	}
	if parsed, err := uuid.Parse(id); err == nil {
		return parsed.String()
	}
	return "[unavailable]"
}

func evidenceSample(source string, run int, role, outcome string, status int, duration int64) model.EvidenceSample {
	s := model.EvidenceSample{Source: source, Run: run, Role: "unknown", Outcome: "unknown", DurationMs: duration, Body: model.EvidenceBody{State: "not_captured"}}
	switch role {
	case "candidate", "control_before", "control_after":
		s.Role = role
	}
	switch outcome {
	case "response", "server_error", "timeout", "transport_error", "unreached", "cancelled":
		s.Outcome = outcome
	}
	if status >= 100 && status <= 599 {
		s.Status = status
	}
	return s
}
