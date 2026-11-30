package model

import (
	"encoding/json"
	"slices"
)

// MarshalJSON omits private replay bytes from ordinary finding reads. Stores
// serialize FindingDetails separately; private artifact payloads retain captures.
func (f Finding) MarshalJSON() ([]byte, error) {
	type public Finding
	f.Details.TimeoutEvidence = publicTimeout(f.Details.TimeoutEvidence)
	f.Details.ServerErrorEvidence = publicServer(f.Details.ServerErrorEvidence)
	f.Details.FormalEvidence = publicFormal(f.Details.FormalEvidence)
	if f.Details.Minimization != nil {
		m := *f.Details.Minimization
		m.TimeoutEvidence = publicTimeout(m.TimeoutEvidence)
		m.ServerErrorEvidence = publicServer(m.ServerErrorEvidence)
		m.FormalEvidence = publicFormal(m.FormalEvidence)
		f.Details.Minimization = &m
	}
	return json.Marshal(public(f))
}

func publicCapture(c *ResponseCapture) *ResponseCapture {
	if c == nil {
		return nil
	}
	copy := *c
	copy.BodyOmitted = copy.BodyOmitted || copy.BodyB64 != ""
	copy.BodyB64 = ""
	return &copy
}
func publicTimeout(e *TimeoutEvidence) *TimeoutEvidence {
	if e == nil {
		return nil
	}
	copy := *e
	copy.Samples = slices.Clone(e.Samples)
	for i := range copy.Samples {
		copy.Samples[i].Response = publicCapture(copy.Samples[i].Response)
	}
	return &copy
}
func publicServer(e *ServerErrorEvidence) *ServerErrorEvidence {
	if e == nil {
		return nil
	}
	copy := *e
	copy.Samples = slices.Clone(e.Samples)
	for i := range copy.Samples {
		copy.Samples[i].Response = publicCapture(copy.Samples[i].Response)
	}
	return &copy
}
func publicFormal(e *FormalEvidence) *FormalEvidence {
	if e == nil {
		return nil
	}
	copy := *e
	copy.Samples = slices.Clone(e.Samples)
	for i := range copy.Samples {
		copy.Samples[i].Response = publicCapture(copy.Samples[i].Response)
	}
	return &copy
}
